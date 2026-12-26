package drive

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/cloudproto"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// cloudUpload 维护 WebDAV/S3 直传状态，持久化上传会话以便续传或重启对账。
type cloudUpload struct {
	svc        *Service
	adapter    cloudproto.Adapter
	acc        Account
	task       store.Task
	state      cloudproto.SessionState
	size       int64
	offset     int64
	recv       int64
	pending    []byte
	partNum    int
	objectKey  string
	pendingKey string
	remotePath string
	release    func()
	client     *http.Client
	finalized  bool
	closed     bool
}

func validateCloudFolder(folder string) error {
	if folder == "" {
		return nil
	}
	for _, seg := range strings.Split(folder, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, "\\\x00\r\n") {
			return errors.New("网盘目录必须是安全的相对路径")
		}
	}
	return nil
}

func cloudObjectKey(acc Account, a store.Task) (string, error) {
	name := oneName(a)
	folder := strings.Trim(acc.Folder, "/")
	if err := validateCloudFolder(folder); err != nil {
		return "", err
	}
	if acc.Provider == ProviderWebDAV {
		return name, nil
	}
	if acc.Provider != ProviderS3 {
		return "", errors.New("不支持的网盘直传类型")
	}
	if folder == "" {
		return name, nil
	}
	return folder + "/" + name, nil
}

func cloudRemotePath(acc Account, objectKey string) string {
	if acc.Provider == ProviderS3 {
		u := url.URL{Scheme: "s3", Host: acc.Bucket, Path: "/" + objectKey}
		return u.String()
	}
	base, err := url.Parse(acc.Endpoint)
	if err != nil {
		return ""
	}
	folder := strings.Trim(acc.Folder, "/")
	p := strings.TrimRight(base.Path, "/")
	if folder != "" {
		p += "/" + folder
	}
	p += "/" + objectKey
	u := url.URL{Scheme: "webdav", Host: base.Host, Path: p}
	return u.String()
}

func cloudPendingKey(acc Account, task store.Task, objectKey string) string {
	identity, _ := json.Marshal([]any{acc.Provider, acc.ID, acc.Endpoint, acc.Region, acc.Bucket, acc.Folder,
		task.ID, task.AccountID, task.PeerKey, task.MsgID, task.FileSize, objectKey})
	return fmt.Sprintf("drive_pending:cloud:%x", sha256.Sum256(identity))
}

func (s Service) cloudHTTPClient(ctx context.Context) (*http.Client, func(), error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	release := func() {}
	if s.Proxy != nil {
		lease, err := s.Proxy.Acquire(ctx)
		if err != nil {
			return nil, release, err
		}
		if lease != nil {
			if lease.Release != nil {
				release = lease.Release
			}
			if lease.URL != "" {
				pu, err := url.Parse(lease.URL)
				if err != nil {
					release()
					return nil, func() {}, errors.New("代理配置无效")
				}
				tr.Proxy = http.ProxyURL(pu)
			}
		}
	}
	hc := &http.Client{Transport: tr, Timeout: 30 * time.Minute}
	cleanup := func() {
		hc.CloseIdleConnections()
		release()
	}
	return hc, cleanup, nil
}

func buildCloudAdapter(s Service, acc Account, hc *http.Client) (cloudproto.Adapter, error) {
	switch acc.Provider {
	case ProviderWebDAV:
		if strings.TrimSpace(acc.Endpoint) == "" {
			return nil, errors.New("WebDAV 必须填写端点地址")
		}
		return cloudproto.NewWebDAVClient(cloudproto.WebDAVConfig{
			Endpoint: acc.Endpoint, Folder: strings.Trim(acc.Folder, "/"),
			Username: acc.Username, Password: acc.Password,
			AllowInsecureLocalTest: s.AllowInsecureLocalTest,
			ReadbackVerification:   true, HTTPClient: hc,
		})
	case ProviderS3:
		if strings.TrimSpace(acc.Endpoint) == "" {
			return nil, errors.New("S3 必须填写端点地址")
		}
		return cloudproto.NewS3Client(cloudproto.S3Config{
			Endpoint: acc.Endpoint, Region: acc.Region, Bucket: acc.Bucket,
			AccessKey: acc.AccessKey, SecretKey: acc.SecretKey, PathStyle: acc.PathStyle,
			AllowInsecureLocalTest: s.AllowInsecureLocalTest, HTTPClient: hc,
		})
	default:
		return nil, errors.New("不支持的网盘直传类型")
	}
}

func (c *cloudUpload) close() {
	if c.closed {
		return
	}
	c.closed = true
	if c.release != nil {
		c.release()
	}
}

func (c *cloudUpload) savePending(ctx context.Context) error {
	b, err := json.Marshal(c.state)
	if err != nil {
		return err
	}
	return c.svc.DB.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: c.pendingKey, Value: string(b)})
	})
}

func (c *cloudUpload) saveRemote(ctx context.Context, state, kind, value string) error {
	parts, _ := json.Marshal(c.state.Parts)
	return c.svc.DB.SaveRemoteObject(ctx, store.RemoteObject{
		TaskID: c.task.ID, Provider: c.state.Provider, AccountRef: c.acc.ID,
		ObjectKey: c.state.ObjectKey, UploadID: c.state.UploadID,
		ConfirmedOffset: c.state.HashedBytes, PartsJSON: string(parts),
		ChecksumKind: kind, ChecksumValue: value, State: state,
	})
}

func sameParts(local, remote []cloudproto.Part) bool {
	if len(local) != len(remote) {
		return false
	}
	for i := range local {
		if local[i].PartNumber != remote[i].PartNumber || local[i].ETag != remote[i].ETag || local[i].Size != remote[i].Size || local[i].SHA256 != remote[i].SHA256 {
			return false
		}
	}
	return true
}

func (c *cloudUpload) prepare(ctx context.Context) error {
	row, err := c.svc.DB.Setting(c.pendingKey)
	if err == nil {
		var prior cloudproto.SessionState
		if json.Unmarshal([]byte(row.Value), &prior) == nil && prior.TotalSize == c.size && prior.ObjectKey == c.objectKey {
			c.state = prior
			done, rerr := c.tryResume(ctx, prior)
			if rerr != nil {
				return rerr
			}
			if done {
				return nil
			}
		}
		_ = c.svc.DB.Write(ctx, func(tx *store.Tx) error { return tx.DeleteSetting(c.pendingKey) })
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	st, err := c.adapter.Begin(ctx, c.objectKey, c.size)
	if err != nil {
		return err
	}
	c.state = st
	c.offset = st.HashedBytes
	c.partNum = len(st.Parts)
	if err := c.savePending(ctx); err != nil {
		return err
	}
	return c.saveRemote(ctx, "uploading", "", "")
}

func (c *cloudUpload) tryResume(ctx context.Context, prior cloudproto.SessionState) (bool, error) {
	insp, err := c.adapter.Inspect(ctx, prior)
	if errors.Is(err, cloudproto.ErrRestartRequired) {
		_ = c.adapter.Abort(ctx, prior)
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("核对云端上传状态失败: %w", err)
	}
	if insp.Completed && insp.Receipt != nil {
		r := insp.Receipt
		if r.Size != c.size || r.ObjectKey != c.objectKey {
			return false, errors.New("云端对象与任务不匹配")
		}
		if r.SHA256 == "" || prior.SHA256 == "" || r.SHA256 != prior.SHA256 {
			return false, errors.New("云端对象缺少可靠的整文件校验结果")
		}
		c.state = prior
		c.state.Completed = true
		c.remotePath = cloudRemotePath(c.acc, c.objectKey)
		if err := c.saveRemote(ctx, "completed", r.ChecksumKind, r.SHA256); err != nil {
			return false, err
		}
		c.finalized = true
		return true, nil
	}
	if c.acc.Provider == ProviderS3 && insp.Exists && !insp.RestartRequired && prior.UploadMode == "multipart" && len(insp.Parts) > 0 && sameParts(prior.Parts, insp.Parts) {
		var total int64
		for _, p := range insp.Parts {
			total += p.Size
		}
		if total == prior.HashedBytes && total > 0 && (total < c.size || prior.SHA256 != "") {
			c.state = prior
			c.state.Parts = insp.Parts
			c.offset = total
			c.partNum = len(insp.Parts)
			if err := c.savePending(ctx); err != nil {
				return false, err
			}
			// 分片已全部上传但确认请求丢失时直接恢复收尾，避免重新读取整个文件。
			if total == c.size {
				if err := c.finish(ctx); err != nil {
					return false, err
				}
			}
			return true, nil
		}
	}
	_ = c.adapter.Abort(ctx, prior)
	return false, nil
}

func (s Service) beginCloud(ctx context.Context, acc Account, a store.Task) (*Upload, error) {
	key, err := cloudObjectKey(acc, a)
	if err != nil {
		return nil, err
	}
	hc, cleanup, err := s.cloudHTTPClient(ctx)
	if err != nil {
		return nil, err
	}
	adapter, err := buildCloudAdapter(s, acc, hc)
	if err != nil {
		cleanup()
		return nil, err
	}
	svc := s
	cu := &cloudUpload{svc: &svc, adapter: adapter, acc: acc, task: a, size: a.FileSize,
		objectKey: key, pendingKey: cloudPendingKey(acc, a, key), remotePath: cloudRemotePath(acc, key),
		client: hc, release: cleanup}
	u := &Upload{db: s.DB, cloud: cu, size: a.FileSize, key: cu.pendingKey}
	if err := cu.prepare(ctx); err != nil {
		cu.close()
		return nil, err
	}
	if cu.finalized {
		u.SHA = cu.state.SHA256
	}
	return u, nil
}

func (u *Upload) writeCloud(ctx context.Context, b []byte) error {
	err := u.writeCloudInner(ctx, b)
	if err == nil && u.cloud != nil && u.cloud.finalized {
		u.SHA = u.cloud.state.SHA256
	}
	return err
}

func (u *Upload) writeCloudInner(ctx context.Context, b []byte) error {
	c := u.cloud
	if c == nil {
		return errors.New("云端上传状态未初始化")
	}
	if c.finalized {
		return nil
	}
	start := c.recv
	c.recv += int64(len(b))
	if c.recv > c.size {
		return errors.New("上传数据超过预期文件大小")
	}
	if c.recv <= c.offset {
		return nil
	}
	from := 0
	if start < c.offset {
		from = int(c.offset - start)
	}
	data := b[from:]
	if c.acc.Provider == ProviderS3 {
		c.pending = append(c.pending, data...)
		return c.flushS3(ctx, c.recv == c.size)
	}
	if len(data) == 0 {
		return nil
	}
	return c.writeWebDAV(ctx, data)
}

func (c *cloudUpload) writeWebDAV(ctx context.Context, data []byte) error {
	if err := c.adapter.WritePart(ctx, &c.state, 1, c.state.HashedBytes, data); err != nil {
		_ = c.savePending(ctx)
		return err
	}
	if err := c.savePending(ctx); err != nil {
		return err
	}
	if err := c.saveRemote(ctx, "uploading", "", c.state.SHA256); err != nil {
		return err
	}
	if c.state.HashedBytes == c.size {
		return c.finish(ctx)
	}
	return nil
}

func (c *cloudUpload) flushS3(ctx context.Context, atEnd bool) error {
	if c.state.UploadMode == "single_put" {
		if int64(len(c.pending)) < c.size {
			return nil
		}
		if err := c.writeS3Part(ctx, 0, c.pending); err != nil {
			return err
		}
		c.pending = nil
		return c.finish(ctx)
	}
	for {
		if !atEnd && int64(len(c.pending)) < cloudproto.MinPartSize {
			return nil
		}
		if len(c.pending) == 0 {
			if c.state.HashedBytes == c.size {
				return c.finish(ctx)
			}
			return nil
		}
		n := len(c.pending)
		if !atEnd {
			n = int(cloudproto.MinPartSize)
		}
		if err := c.writeS3Part(ctx, c.state.HashedBytes, c.pending[:n]); err != nil {
			return err
		}
		c.pending = append([]byte(nil), c.pending[n:]...)
		if c.state.HashedBytes == c.size {
			if len(c.pending) != 0 {
				return errors.New("S3 上传已超出预期大小")
			}
			return c.finish(ctx)
		}
		if !atEnd {
			return nil
		}
	}
}

// writeS3Part 顺序写入一个 S3 对象分片并持久化可恢复状态。
func (c *cloudUpload) writeS3Part(ctx context.Context, offset int64, chunk []byte) error {
	partNum := c.partNum + 1
	if err := c.adapter.WritePart(ctx, &c.state, partNum, offset, chunk); err != nil {
		_ = c.savePending(ctx)
		return err
	}
	c.partNum = partNum
	c.offset = c.state.HashedBytes
	if err := c.savePending(ctx); err != nil {
		return err
	}
	return c.saveRemote(ctx, "uploading", "", c.state.SHA256)
}

// finish 确认远端对象并校验整文件摘要后落库完成状态。
func (c *cloudUpload) finish(ctx context.Context) error {
	if c.finalized {
		return nil
	}
	if c.state.HashedBytes != c.size || c.state.SHA256 == "" {
		return errors.New("云端上传尚未完成整文件摘要计算")
	}
	expected := c.state.SHA256
	receipt, err := c.adapter.Finalize(ctx, &c.state, expected)
	if err != nil {
		_ = c.savePending(ctx)
		return err
	}
	if receipt.Size != c.size || receipt.ObjectKey != c.objectKey {
		return errors.New("云端对象大小或路径校验失败")
	}
	if receipt.SHA256 == "" || !strings.EqualFold(receipt.SHA256, expected) {
		return errors.New("云端对象缺少可靠的整文件 SHA-256 校验结果")
	}
	c.state.Completed = true
	c.remotePath = cloudRemotePath(c.acc, c.objectKey)
	if err := c.savePending(ctx); err != nil {
		return err
	}
	if err := c.saveRemote(ctx, "completed", receipt.ChecksumKind, receipt.SHA256); err != nil {
		return err
	}
	c.finalized = true
	return nil
}
