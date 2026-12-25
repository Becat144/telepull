package drive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

const onePart = 320 << 10

// OneDrive 的 QuickXorHash 用于核对远端数据，任务索引仍保存本地 SHA-256。
// 每 160 个字节旋转位置重复，接收时先折叠，结束时再旋转。
type oneState struct {
	itemURL string
	fold    [160]byte
}

func (s *oneState) add(b []byte, offset int64) {
	for i, v := range b {
		s.fold[(offset+int64(i))%160] ^= v
	}
}

func (s *oneState) checksum(size int64) string {
	var sum [20]byte
	binary.LittleEndian.PutUint64(sum[12:], uint64(size))
	for i, v := range s.fold {
		bit := i * 11 % 160
		sum[bit/8] ^= v << (bit % 8)
		sum[(bit/8+1)%20] ^= v >> (8 - bit%8)
	}
	return base64.StdEncoding.EncodeToString(sum[:])
}

type oneItem struct {
	ID, WebURL         string
	Size               int64
	File               struct{ Hashes struct{ QuickXorHash string } }
	NextExpectedRanges []string
}

func oneSafeURL(raw string, upload bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" || u.Path == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if strings.HasSuffix(host, ".sharepoint.com") {
		return true
	}
	if upload {
		return strings.HasSuffix(host, ".up.1drv.com") || host == "api.onedrive.com"
	}
	return host == "onedrive.live.com"
}

func oneName(a store.Task) string {
	name := path.Base(strings.ReplaceAll(a.FileName, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune("\"*:<>?/\\|#%", r) {
			return '_'
		}
		return r
	}, name)
	name = strings.Trim(name, " .")
	if name == "" {
		name = "video.mp4"
	}
	if runes := []rune(name); len(runes) > 88 {
		name = string(runes[:72]) + string(runes[len(runes)-16:])
	}
	// 重试复用相同文件名，主动重新下载分配新的任务编号。
	return fmt.Sprintf("%d_%d_%d_%s", a.SourceID, a.MsgID, a.ID, name)
}

func (s Service) beginOneDrive(ctx context.Context, acc Account, a store.Task) (*Upload, error) {
	if acc.ID == "" || acc.Folder == "" || acc.Folder == "." || acc.Folder == ".." || strings.ContainsAny(acc.Folder, "/:\\?#") || a.FileSize <= 0 {
		return nil, errors.New("OneDrive 账号、目录或文件大小无效")
	}
	c, err := s.connect(ctx, acc)
	if err != nil {
		return nil, err
	}
	u, err := s.startOneDrive(ctx, c, a)
	if err != nil {
		c.close()
	}
	return u, err
}

func (s Service) startOneDrive(ctx context.Context, c *client, a store.Task) (*Upload, error) {
	name := oneName(a)
	itemURL := "https://graph.microsoft.com/v1.0/me/drive/items/" + url.PathEscape(c.acc.Folder) + ":/" + url.PathEscape(name)
	identity, _ := json.Marshal([]any{c.acc.ID, c.acc.Folder, a.AccountID, a.PeerKey, a.MsgID, a.ID, a.FileSize, name})
	u := &Upload{c: c, db: s.DB, size: a.FileSize, digest: sha256.New(), one: &oneState{itemURL: itemURL}, key: fmt.Sprintf("drive_pending:onedrive:%x", sha256.Sum256(identity))}
	row, err := s.DB.Setting(u.key)
	if err == nil {
		sha, quick, ok := strings.Cut(row.Value, ":")
		decoded, e := hex.DecodeString(sha)
		if !ok || e != nil || len(decoded) != sha256.Size || quick == "" {
			return nil, errors.New("OneDrive 待确认记录无效")
		}
		status, e := u.oneLookup(ctx, sha, quick)
		if e == nil {
			return u, nil
		}
		if status != 404 {
			return nil, e
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	payload, _ := json.Marshal(map[string]any{"item": map[string]string{"@microsoft.graph.conflictBehavior": "fail", "name": name}})
	var session struct{ UploadURL string }
	if _, err = c.oneRequest(ctx, "POST", itemURL+":/createUploadSession", payload, "", true, &session); err != nil {
		return nil, err
	}
	if !oneSafeURL(session.UploadURL, true) {
		return nil, errors.New("OneDrive 上传会话地址无效")
	}
	u.session = session.UploadURL
	return u, nil
}

// 上传会话地址自带授权信息，只保留在内存中，不对其发送 Graph 令牌。
func (c *client) oneRequest(ctx context.Context, method, target string, body []byte, span string, graph bool, out any) (int, error) {
	req, e := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if e != nil {
		return -1, errors.New("OneDrive 请求无效")
	}
	if graph {
		if e = c.authorize(ctx, nil); e != nil {
			return -1, e
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
	} else if span != "" {
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Content-Range", span)
	}
	res, e := c.http.Do(req)
	if e != nil {
		return 0, errors.New("OneDrive 网络请求失败")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return res.StatusCode, fmt.Errorf("OneDrive 请求失败 (HTTP %d)", res.StatusCode)
	}
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out) != nil {
		return 0, errors.New("OneDrive 响应无效")
	}
	return res.StatusCode, nil
}

func (u *Upload) oneLookup(ctx context.Context, sha, quick string) (int, error) {
	var f oneItem
	status, e := u.c.oneRequest(ctx, "GET", u.one.itemURL+"?$select=id,size,webUrl,file", nil, "", true, &f)
	if e != nil {
		return status, e
	}
	return status, u.verifyOne(f, sha, quick)
}

func (u *Upload) verifyOne(f oneItem, sha, quick string) error {
	if f.ID == "" || !oneSafeURL(f.WebURL, false) || f.Size != u.size || sha == "" || quick == "" || quick != f.File.Hashes.QuickXorHash {
		return errors.New("OneDrive 文件信息、大小或 QuickXorHash 校验失败")
	}
	u.id, u.remotePath, u.SHA, u.offset = f.ID, f.WebURL, sha, u.size
	return nil
}

func (u *Upload) writeOneDrive(ctx context.Context, b []byte) error {
	start := u.offset
	end := start + int64(len(b))
	if len(b) == 0 || len(b) >= 60<<20 || end > u.size || end < u.size && len(b)%onePart != 0 {
		return errors.New("OneDrive 分块长度无效")
	}
	u.digest.Write(b)
	u.one.add(b, start)
	var sha, quick string
	if end == u.size {
		sha, quick = hex.EncodeToString(u.digest.Sum(nil)), u.one.checksum(end)
		if e := u.db.Write(ctx, func(tx *store.Tx) error { return tx.SaveSetting(store.Setting{Key: u.key, Value: sha + ":" + quick}) }); e != nil {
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
		var f oneItem
		var status int
		var e error
		if probe {
			status, e = u.c.oneRequest(ctx, "GET", u.session, nil, "", false, &f)
		} else {
			span := fmt.Sprintf("bytes %d-%d/%d", u.offset, end-1, u.size)
			status, e = u.c.oneRequest(ctx, "PUT", u.session, b[u.offset-start:], span, false, &f)
		}
		if e != nil {
			if status == 0 || status == 416 || status == 429 || status >= 500 {
				probe = true
				continue
			}
			if (status == 404 || status == 410 || status == 409) && end == u.size {
				_, err := u.oneLookup(ctx, sha, quick)
				return err
			}
			return e
		}
		if !probe && (status == 200 || status == 201) {
			if end != u.size {
				return errors.New("OneDrive 提前结束上传")
			}
			if f.File.Hashes.QuickXorHash == "" || f.WebURL == "" {
				_, err := u.oneLookup(ctx, sha, quick)
				return err
			}
			return u.verifyOne(f, sha, quick)
		}
		if len(f.NextExpectedRanges) != 1 {
			return errors.New("OneDrive 接收范围不连续")
		}
		first, _, ok := strings.Cut(f.NextExpectedRanges[0], "-")
		next, err := strconv.ParseInt(first, 10, 64)
		if !ok || err != nil || next < u.offset || next > end || next < u.size && next%onePart != 0 {
			return errors.New("OneDrive 分块确认越界")
		}
		u.offset = next
		if next == end && end < u.size {
			return nil
		}
		if next == u.size {
			_, err := u.oneLookup(ctx, sha, quick)
			return err
		}
		probe = false
	}
	return errors.New("OneDrive 多次重试后仍未确认分块")
}
