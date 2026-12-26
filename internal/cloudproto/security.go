package cloudproto

import (
 "context"
 "errors"
 "fmt"
 "io"
 "net"
 "net/http"
 "net/url"
 "strings"
 "time"
)

func ValidateEndpoint(rawURL string, allowInsecureLocalTest bool) (*url.URL, error) {
 u, err := url.Parse(rawURL)
 if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" { return nil, fmt.Errorf("端点必须是无凭据、查询参数和片段的绝对 URL") }
 if u.Scheme != "https" {
  ip := net.ParseIP(u.Hostname())
  local := strings.EqualFold(u.Hostname(), "localhost") || ip != nil && ip.IsLoopback()
  if u.Scheme != "http" || !allowInsecureLocalTest || !local { return nil, fmt.Errorf("端点必须使用 HTTPS；仅测试模式允许回环 HTTP") }
 }
 for _, part := range strings.Split(u.Path, "/") { if part == ".." || part == "." || strings.ContainsAny(part, "\\\x00\r\n") { return nil, fmt.Errorf("端点路径无效") } }
 u.Path = strings.TrimRight(u.Path, "/")
 u.RawPath = ""
 return u, nil
}

func secureClient(client *http.Client) *http.Client {
 c := http.Client{Timeout: 30 * time.Minute}
 if client != nil { c = *client }
 // 签名和 WebDAV Destination 均绑定原始地址，禁止自动重定向后重新发送凭据或写请求。
 c.CheckRedirect = func(req *http.Request, via []*http.Request) error { return fmt.Errorf("禁止存储端点重定向") }
 c.Jar = nil
 return &c
}

func doRequest(client *http.Client, req *http.Request) (*http.Response, error) {
 resp, err := client.Do(req)
 if err != nil {
  if resp != nil && resp.Body != nil { resp.Body.Close() }
  if req.Context().Err() != nil { return nil, req.Context().Err() }
  // 不返回可能携带服务商签名地址或敏感路径的 url.Error。
  return nil, fmt.Errorf("存储请求未得到可靠响应")
 }
 return resp, nil
}

func responseError(resp *http.Response) error {
 switch resp.StatusCode {
 case http.StatusNotFound: return ErrNotFound
 case http.StatusConflict, http.StatusPreconditionFailed: return ErrConflict
 default: return fmt.Errorf("存储服务返回 HTTP %d", resp.StatusCode)
 }
}

func closeResponse(resp *http.Response) { _, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024)); _ = resp.Body.Close() }
func successful(resp *http.Response) bool { return resp.StatusCode >= 200 && resp.StatusCode < 300 }
func contextError(ctx context.Context, err error) error { if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) { return err }; if ctx.Err() != nil { return ctx.Err() }; return err }
