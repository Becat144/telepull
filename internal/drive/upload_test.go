package drive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestChunkResumeAndVerify(t *testing.T) {
	db, e := store.Open(filepath.Join(t.TempDir(), "db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	data := bytes.Repeat([]byte{42}, 524289)
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	ranges := []string{"bytes 0-524287/524289", "bytes */524289", "bytes 262144-524287/524289", "bytes 524288-524288/524289"}
	i := 0
	tr := roundTrip(func(r *http.Request) (*http.Response, error) {
		if i >= len(ranges) || r.Header.Get("Content-Range") != ranges[i] {
			t.Fatalf("分块范围错误 %v", r.Header)
		}
		body, _ := io.ReadAll(r.Body)
		if len(body) != []int{524288, 0, 262144, 1}[i] {
			t.Fatalf("上传长度错误 %d", len(body))
		}
		i++
		resp := &http.Response{StatusCode: 308, Header: http.Header{}, Body: http.NoBody}
		switch i {
		case 1:
			resp.StatusCode = 503
		case 2:
			resp.Header.Set("Range", "bytes=0-262143")
		case 3:
			resp.Header.Set("Range", "bytes=0-524287")
		case 4:
			resp.StatusCode = 200
			resp.Body = io.NopCloser(strings.NewReader(fmt.Sprintf(`{"id":"abc","size":"524289","sha256Checksum":"%s"}`, sum)))
		}
		return resp, nil
	})
	u := Upload{c: &client{http: &http.Client{Transport: tr}, token: "ok", expires: time.Now().Add(time.Hour)}, db: db, key: "pending", id: "abc", session: "https://www.googleapis.com/upload/test", size: int64(len(data)), digest: sha256.New()}
	if e = u.Write(context.Background(), data[:524288]); e != nil || u.SHA != "" {
		t.Fatal(e)
	}
	if e = u.Write(context.Background(), data[524288:]); e != nil || u.SHA != sum || i != 4 {
		t.Fatal(e)
	}
}
func TestDriveRejectInvalidReceipt(t *testing.T) {
	u := Upload{id: "a", size: 4}
	for _, f := range []file{{"b", 4, "hash", false}, {"a", 3, "hash", false}, {"a", 4, "other", false}, {"a", 4, "hash", true}} {
		if u.check(f, "hash") == nil || u.SHA != "" {
			t.Fatal("错误回执被接受")
		}
	}
}
