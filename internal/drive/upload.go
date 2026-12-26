package drive

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

var validID = regexp.MustCompile("^[a-zA-Z0-9_-]+$")

const fields = "id,size,sha256Checksum,trashed"

type file struct {
	ID             string
	Size           int64 `json:"size,string"`
	SHA256Checksum string
	Trashed        bool
}
type Upload struct {
	c                *client
	cloud            *cloudUpload
	db               *store.Store
	id, session, key string
	remotePath       string
	size, offset     int64
	digest           hash.Hash
	one              *oneState
	SHA              string
}

func (u *Upload) Close() {
	if u.cloud != nil {
		u.cloud.close()
		return
	}
	if u.c != nil {
		u.c.close()
	}
}
func (u *Upload) Path() string {
	if u.cloud != nil {
		if u.cloud.remotePath == "" {
			u.cloud.remotePath = cloudRemotePath(u.cloud.acc, u.cloud.objectKey)
		}
		return u.cloud.remotePath
	}
	if u.remotePath != "" {
		return u.remotePath
	}
	return "https://drive.google.com/file/d/" + u.id + "/view"
}
func (u *Upload) Complete(tx *store.Tx) error { return tx.DeleteSetting(u.key) }
func (u *Upload) check(f file, sha string) error {
	if f.Trashed || f.ID != u.id || f.Size != u.size || sha == "" || f.SHA256Checksum != sha {
		return errors.New("Google Drive 文件大小或 SHA-256 校验失败")
	}
	u.SHA = sha
	return nil
}

func (s Service) Begin(ctx context.Context, acc Account, a store.Task) (*Upload, error) {
	if acc.Provider == ProviderOneDrive {
		return s.beginOneDrive(ctx, acc, a)
	}
	if acc.Provider == ProviderWebDAV || acc.Provider == ProviderS3 {
		return s.beginCloud(ctx, acc, a)
	}
	c, e := s.connect(ctx, acc)
	if e != nil {
		return nil, e
	}
	ok := false
	defer func() {
		if !ok {
			c.close()
		}
	}()
	u := &Upload{c: c, db: s.DB, size: a.FileSize, digest: sha256.New(), key: fmt.Sprintf("drive_pending:%s:%s:%d:%d:%s:%d", acc.ID, acc.Folder, a.ID, a.AccountID, a.PeerKey, a.MsgID)}
	// 末块前保存预分配 ID 和摘要。确认响应丢失或断电后先核对同一个文件。
	row, e := s.DB.Setting(u.key)
	if e == nil {
		id, sha, found := strings.Cut(row.Value, ":")
		if !found || !validID.MatchString(id) || len(sha) != 64 {
			return nil, errors.New("Google Drive 待确认记录无效")
		}
		u.id = id
		var f file
		status, _, err := c.request(ctx, "GET", api+"/"+id+"?fields="+fields, nil, "", &f)
		if err == nil {
			if e = u.check(f, sha); e != nil {
				return nil, e
			}
			ok = true
			return u, nil
		}
		if status != 404 {
			return nil, err
		}
	} else if errors.Is(e, sql.ErrNoRows) {
		var ids struct{ IDs []string }
		if _, _, e = c.request(ctx, "GET", api+"/generateIds?count=1&space=drive", nil, "", &ids); e != nil {
			return nil, e
		}
		if len(ids.IDs) != 1 || !validID.MatchString(ids.IDs[0]) {
			return nil, errors.New("无法分配 Google Drive 文件编号")
		}
		u.id = ids.IDs[0]
	} else {
		return nil, e
	}
	name := path.Base(strings.ReplaceAll(a.FileName, "\\", "/"))
	if name == "." || name == "/" || name == ".." {
		name = "video.mp4"
	}
	meta, _ := json.Marshal(map[string]any{"id": u.id, "parents": []string{acc.Folder}, "name": fmt.Sprintf("%d_%d_%s", a.SourceID, a.MsgID, name)})
	_, headers, e := c.request(ctx, "POST", "https://www.googleapis.com/upload/drive/v3/files?uploadType=resumable&fields="+fields, meta, "", nil)
	if e != nil {
		return nil, e
	}
	u.session = headers.Get("Location")
	loc, e := url.Parse(u.session)
	if e != nil || loc.Scheme != "https" || loc.User != nil || loc.Host != "www.googleapis.com" || !strings.HasPrefix(loc.Path, "/upload/") {
		return nil, errors.New("Google Drive 上传会话地址无效")
	}
	ok = true
	return u, nil
}

func (u *Upload) Write(ctx context.Context, b []byte) error {
	if u.cloud != nil {
		return u.writeCloud(ctx, b)
	}
	if u.one != nil {
		return u.writeOneDrive(ctx, b)
	}
	start := u.offset
	end := start + int64(len(b))
	if len(b) == 0 || end > u.size || end < u.size && len(b)%(256<<10) != 0 {
		return errors.New("Google Drive 分块长度无效")
	}
	u.digest.Write(b)
	sha := ""
	if end == u.size {
		sha = hex.EncodeToString(u.digest.Sum(nil))
		if e := u.db.Write(ctx, func(tx *store.Tx) error { return tx.SaveSetting(store.Setting{Key: u.key, Value: u.id + ":" + sha}) }); e != nil {
			return e
		}
	}
	probe := false
	for attempt := 0; attempt < 6; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		data := b[u.offset-start:]
		span := fmt.Sprintf("bytes %d-%d/%d", u.offset, end-1, u.size)
		if probe {
			data = nil
			span = fmt.Sprintf("bytes */%d", u.size)
		}
		var f file
		status, h, e := u.c.request(ctx, "PUT", u.session, data, span, &f)
		if e != nil {
			if status == 0 || status == 401 || status == 429 || status >= 500 {
				probe = true
				continue
			}
			return e
		}
		if status != 308 {
			return u.check(f, sha)
		}
		next := int64(0)
		if v := h.Get("Range"); v != "" {
			last, ok := strings.CutPrefix(v, "bytes=0-")
			n, err := strconv.ParseInt(last, 10, 64)
			if !ok || err != nil || n < 0 {
				return errors.New("无法解析 Google Drive 已接收范围")
			}
			next = n + 1
		}
		if next < u.offset || next > end {
			return errors.New("Google Drive 分块确认越界")
		}
		u.offset = next
		if next == end && end < u.size {
			return nil
		}
		probe = next == end
	}
	return errors.New("Google Drive 多次尝试后仍未确认分块")
}
