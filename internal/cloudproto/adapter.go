package cloudproto

import (
 "context"
 "crypto/rand"
 "crypto/sha256"
 "encoding"
 "encoding/hex"
 "errors"
 "fmt"
 "hash"
 "sort"
 "strings"
)

var (
 ErrConflict = errors.New("远端对象已存在或已改变")
 ErrNotFound = errors.New("远端对象或上传会话不存在")
 ErrVerification = errors.New("远端对象无法可靠核验")
 ErrInvalidState = errors.New("上传会话状态无效")
 ErrRestartRequired = errors.New("此上传必须从头重传")
)

const MinPartSize int64 = 5 * 1024 * 1024

type Adapter interface {
 Probe(context.Context) (ProbeResult, error)
 Begin(context.Context, string, int64) (SessionState, error)
 WritePart(context.Context, *SessionState, int, int64, []byte) error
 Inspect(context.Context, SessionState) (Inspection, error)
 Finalize(context.Context, *SessionState, string) (RemoteReceipt, error)
 Abort(context.Context, SessionState) error
}

type ProbeResult struct {
 OK bool `json:"ok"`
 Capabilities []string `json:"capabilities"`
 UploadMode string `json:"upload_mode"`
 Detail string `json:"detail"`
}

type Part struct {
 PartNumber int `json:"part_number"`
 ETag string `json:"etag"`
 Size int64 `json:"size"`
 SHA256 string `json:"sha256"`
}

// 同一会话由一个调用方顺序操作；每次调用后应持久化状态，包括失败返回时的恢复信息。
type SessionState struct {
 Provider string `json:"provider"`
 Scope string `json:"scope"`
 ObjectKey string `json:"object_key"`
 TotalSize int64 `json:"total_size"`
 SessionID string `json:"session_id"`
 UploadID string `json:"upload_id,omitempty"`
 TempKey string `json:"temp_key,omitempty"`
 UploadMode string `json:"upload_mode"`
 Parts []Part `json:"parts"`
 HashedBytes int64 `json:"hashed_bytes"`
 HashState []byte `json:"hash_state,omitempty"`
 SHA256 string `json:"sha256,omitempty"`
 RemoteETag string `json:"remote_etag,omitempty"`
 Completed bool `json:"completed"`
}

type Inspection struct {
 Exists bool `json:"exists"`
 Completed bool `json:"completed"`
 RestartRequired bool `json:"restart_required"`
 Parts []Part `json:"parts"`
 Receipt *RemoteReceipt `json:"receipt,omitempty"`
}

type RemoteReceipt struct {
 ObjectKey string `json:"object_key"`
 Size int64 `json:"size"`
 ETag string `json:"etag"`
 SHA256 string `json:"sha256,omitempty"`
 ChecksumKind string `json:"checksum_kind"`
}

func newState(provider, scope, key string, size int64) (SessionState, error) {
 if err := validateKey(key); err != nil { return SessionState{}, err }
 if size < 0 { return SessionState{}, fmt.Errorf("文件大小必须已知且非负") }
 var id [16]byte
 if _, err := rand.Read(id[:]); err != nil { return SessionState{}, err }
 return SessionState{Provider: provider, Scope: scope, ObjectKey: key, TotalSize: size, SessionID: hex.EncodeToString(id[:]), Parts: []Part{}}, nil
}

func validateKey(key string) error {
 if key == "" || strings.HasPrefix(key, "/") || strings.ContainsAny(key, "\\\x00\r\n") { return fmt.Errorf("对象路径必须是安全的相对路径") }
 for _, p := range strings.Split(key, "/") {
  if p == "" || p == "." || p == ".." { return fmt.Errorf("对象路径不能包含空段或上级目录") }
 }
 return nil
}

func validateState(s SessionState, provider, scope string) error {
 if s.Provider != provider || s.Scope != scope || s.TotalSize < 0 || len(s.SessionID) != 32 { return ErrInvalidState }
 if _, err := hex.DecodeString(s.SessionID); err != nil { return ErrInvalidState }
 return validateKey(s.ObjectKey)
}

func restoreHash(s SessionState) (hash.Hash, error) {
 h := sha256.New()
 if len(s.HashState) != 0 {
  if err := h.(encoding.BinaryUnmarshaler).UnmarshalBinary(s.HashState); err != nil { return nil, ErrInvalidState }
 } else if s.HashedBytes != 0 { return nil, ErrInvalidState }
 return h, nil
}

func advanceHash(s *SessionState, chunk []byte) error {
 h, err := restoreHash(*s)
 if err != nil { return err }
 _, _ = h.Write(chunk)
 s.HashState, err = h.(encoding.BinaryMarshaler).MarshalBinary()
 if err != nil { return err }
 s.HashedBytes += int64(len(chunk))
 if s.HashedBytes == s.TotalSize { s.SHA256 = hex.EncodeToString(h.Sum(nil)) }
 return nil
}

func expectedHash(s *SessionState, expected string) error {
 b, err := hex.DecodeString(expected)
 if err != nil || len(b) != sha256.Size { return fmt.Errorf("必须提供完整的 SHA256 十六进制摘要") }
 if s.HashedBytes != s.TotalSize { return ErrVerification }
 h, err := restoreHash(*s)
 if err != nil { return err }
 actual := hex.EncodeToString(h.Sum(nil))
 if actual != strings.ToLower(expected) { return fmt.Errorf("%w: 本地整文件摘要不匹配", ErrVerification) }
 s.SHA256 = actual
 return nil
}

func digest(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
func sortedParts(parts []Part) []Part { p := append([]Part(nil), parts...); sort.Slice(p, func(i,j int) bool { return p[i].PartNumber < p[j].PartNumber }); return p }
func receipt(s SessionState, etag string) RemoteReceipt {
 kind := "size"
 if s.SHA256 != "" { kind = "sha256" }
 return RemoteReceipt{ObjectKey:s.ObjectKey, Size:s.TotalSize, ETag:etag, SHA256:s.SHA256, ChecksumKind:kind}
}
