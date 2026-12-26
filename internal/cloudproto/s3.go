package cloudproto

import (
 "bytes"
 "context"
 "crypto/hmac"
 "crypto/sha256"
 "encoding/hex"
 "encoding/xml"
 "fmt"
 "io"
 "net/http"
 "net/url"
 "sort"
 "strconv"
 "strings"
 "time"
)

type S3Config struct {
 Endpoint string
 Region string
 Bucket string
 AccessKey string
 SecretKey string
 SessionToken string
 PathStyle bool
 AllowInsecureLocalTest bool
 HTTPClient *http.Client
}

type S3Client struct {
 endpoint *url.URL
 region, bucket, accessKey, secretKey, sessionToken string
 pathStyle bool
 client *http.Client
}

var _ Adapter = (*S3Client)(nil)

func NewS3Client(cfg S3Config) (*S3Client, error) {
 u, err := ValidateEndpoint(cfg.Endpoint, cfg.AllowInsecureLocalTest)
 if err != nil { return nil, err }
 if cfg.AccessKey == "" || cfg.SecretKey == "" || cfg.Bucket == "" || strings.ContainsAny(cfg.Bucket, "/\\\r\n") || cfg.Bucket == "." || cfg.Bucket == ".." { return nil, fmt.Errorf("S3 必须配置合法的桶名和凭据") }
 if !cfg.PathStyle {
  for _, c := range cfg.Bucket { if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.') { return nil, fmt.Errorf("虚拟主机桶名必须符合 DNS 格式") } }
  if netHost := u.Hostname(); strings.Contains(netHost, ":") { return nil, fmt.Errorf("IPv6 端点必须使用路径式寻址") }
 }
 if cfg.Region == "" { cfg.Region = "us-east-1" }
 return &S3Client{endpoint:u, region:cfg.Region, bucket:cfg.Bucket, accessKey:cfg.AccessKey, secretKey:cfg.SecretKey, sessionToken:cfg.SessionToken, pathStyle:cfg.PathStyle, client:secureClient(cfg.HTTPClient)}, nil
}

func (c *S3Client) objectURL(key string, query url.Values) *url.URL {
 u := *c.endpoint
 if c.pathStyle { u.Path += "/" + c.bucket } else { u.Host = c.bucket + "." + u.Host }
 if key != "" { u.Path += "/" + key }
 u.RawPath = awsEscape(u.Path, true)
 u.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
 return &u
}
func (c *S3Client) scope() string { return c.objectURL("", nil).String() }

func awsEscape(s string, slash bool) string {
 const digits = "0123456789ABCDEF"
 var b strings.Builder
 for i := 0; i < len(s); i++ {
  v := s[i]
  if v >= 'a' && v <= 'z' || v >= 'A' && v <= 'Z' || v >= '0' && v <= '9' || strings.ContainsRune("-_.~", rune(v)) || slash && v == '/' { b.WriteByte(v) } else { b.WriteByte('%'); b.WriteByte(digits[v>>4]); b.WriteByte(digits[v&15]) }
 }
 return b.String()
}
func hmacSHA256(key []byte, data string) []byte { h := hmac.New(sha256.New, key); _, _ = h.Write([]byte(data)); return h.Sum(nil) }

func (c *S3Client) sign(req *http.Request, payloadHash string, now time.Time) {
 date := now.UTC().Format("20060102")
 stamp := now.UTC().Format("20060102T150405Z")
 req.Header.Set("X-Amz-Date", stamp)
 req.Header.Set("X-Amz-Content-Sha256", payloadHash)
 if c.sessionToken != "" { req.Header.Set("X-Amz-Security-Token", c.sessionToken) }
 values := map[string]string{"host":req.URL.Host}
 for key, v := range req.Header {
  if strings.EqualFold(key, "Authorization") { continue }
  normalized := make([]string,len(v))
  for i := range v { normalized[i] = strings.Join(strings.Fields(v[i]), " ") }
  values[strings.ToLower(key)] = strings.Join(normalized, ",")
 }
 keys := make([]string,0,len(values))
 for k := range values { keys = append(keys,k) }
 sort.Strings(keys)
 var headers strings.Builder
 for _, k := range keys { headers.WriteString(k+":"+values[k]+"\n") }
 signed := strings.Join(keys,";")
 canonical := strings.Join([]string{req.Method, awsEscape(req.URL.Path,true), req.URL.RawQuery, headers.String(), signed, payloadHash},"\n")
 scope := date+"/"+c.region+"/s3/aws4_request"
 signingKey := hmacSHA256(hmacSHA256(hmacSHA256(hmacSHA256([]byte("AWS4"+c.secretKey),date),c.region),"s3"),"aws4_request")
 signature := hex.EncodeToString(hmacSHA256(signingKey,"AWS4-HMAC-SHA256\n"+stamp+"\n"+scope+"\n"+digest([]byte(canonical))))
 req.Header.Set("Authorization","AWS4-HMAC-SHA256 Credential="+c.accessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+signature)
}

func (c *S3Client) request(ctx context.Context, method, key string, query url.Values, body []byte, headers http.Header) (*http.Response,error) {
 req, err := http.NewRequestWithContext(ctx,method,c.objectURL(key,query).String(),bytes.NewReader(body))
 if err != nil { return nil, err }
 if headers != nil { req.Header = headers.Clone() }
 c.sign(req,digest(body),time.Now())
 return doRequest(c.client,req)
}

type s3Object struct { size int64; etag, session, sha256 string }
func (c *S3Client) head(ctx context.Context, key string) (s3Object,error) {
 resp,err := c.request(ctx,http.MethodHead,key,nil,nil,nil)
 if err != nil { return s3Object{},err }
 defer closeResponse(resp)
 if !successful(resp) { return s3Object{},responseError(resp) }
 size,err := strconv.ParseInt(resp.Header.Get("Content-Length"),10,64)
 if err != nil || size < 0 { return s3Object{},ErrVerification }
 return s3Object{size:size,etag:resp.Header.Get("ETag"),session:resp.Header.Get("X-Amz-Meta-Tgdl-Session"),sha256:resp.Header.Get("X-Amz-Meta-Tgdl-Sha256")},nil
}
func (c *S3Client) completed(ctx context.Context, s SessionState) (RemoteReceipt,error) {
 obj,err := c.head(ctx,s.ObjectKey)
 if err != nil { return RemoteReceipt{},err }
 if obj.session != s.SessionID { return RemoteReceipt{},ErrConflict }
 if obj.size != s.TotalSize || obj.sha256 != "" && s.SHA256 != "" && obj.sha256 != s.SHA256 { return RemoteReceipt{},ErrVerification }
 return receipt(s,obj.etag),nil
}

func (c *S3Client) Probe(ctx context.Context) (ProbeResult,error) {
 result := ProbeResult{Capabilities:[]string{},UploadMode:"multipart"}
 resp,err := c.request(ctx,http.MethodHead,"",nil,nil,nil)
 if err != nil { return result,err }
 defer closeResponse(resp)
 if !successful(resp) { return result,responseError(resp) }
 result.OK = true
 result.Capabilities = []string{"sigv4","multipart","list_parts","conditional_put","sha256"}
 result.Detail = "桶可访问；写入、条件发布和 multipart 权限仍需实际上传确认；非末片至少 5 MiB"
 return result,nil
}

func (c *S3Client) Begin(ctx context.Context,key string,totalSize int64) (SessionState,error) {
 s,err := newState("s3",c.scope(),key,totalSize)
 if err != nil { return s,err }
 if _,err = c.head(ctx,key); err == nil { return s,ErrConflict } else if err != ErrNotFound { return s,err }
 if totalSize <= MinPartSize { s.UploadMode = "single_put"; return s,nil }
 s.UploadMode = "multipart"
 resp,err := c.request(ctx,http.MethodPost,key,url.Values{"uploads":{ "" }},nil,http.Header{"X-Amz-Meta-Tgdl-Session":{s.SessionID}})
 if err != nil { return s,err }
 defer closeResponse(resp)
 if !successful(resp) { return s,responseError(resp) }
 var out struct { UploadID string `xml:"UploadId"` }
 if err = xml.NewDecoder(io.LimitReader(resp.Body,1024*1024)).Decode(&out); err != nil { return s,fmt.Errorf("S3 上传会话响应无效") }
 if out.UploadID == "" { return s,ErrVerification }
 s.UploadID = out.UploadID
 return s,nil
}

func (c *S3Client) WritePart(ctx context.Context,s *SessionState,number int,offset int64,chunk []byte) error {
 if s == nil { return ErrInvalidState }
 if err := validateState(*s,"s3",c.scope()); err != nil { return err }
 if s.Completed || number < 1 || number > 10000 || offset < 0 || offset > s.TotalSize || int64(len(chunk)) > s.TotalSize-offset { return ErrInvalidState }
 hash := digest(chunk)
 if s.UploadMode == "single_put" {
  if number != 1 || offset != 0 || int64(len(chunk)) != s.TotalSize { return ErrInvalidState }
  if s.SHA256 != "" && s.SHA256 != hash { return ErrConflict }
  if s.SHA256 == "" { if err := advanceHash(s,chunk); err != nil { return err } }
  if r,err := c.completed(ctx,*s); err == nil { s.RemoteETag=r.ETag; s.Parts=[]Part{{1,r.ETag,s.TotalSize,hash}}; return nil } else if err != ErrNotFound { return err }
  resp,err := c.request(ctx,http.MethodPut,s.ObjectKey,nil,chunk,http.Header{"If-None-Match":{"*"},"X-Amz-Meta-Tgdl-Session":{s.SessionID},"X-Amz-Meta-Tgdl-Sha256":{hash}})
  if err != nil { return err }
  defer closeResponse(resp)
  if !successful(resp) { return responseError(resp) }
  r,err := c.completed(ctx,*s)
  if err != nil { return err }
  s.RemoteETag=r.ETag
  s.Parts=[]Part{{1,r.ETag,s.TotalSize,hash}}
  return nil
 }
 if s.UploadMode != "multipart" || s.UploadID == "" || len(chunk) == 0 || int64(len(chunk)) > 5*1024*1024*1024 { return ErrInvalidState }
 if offset+int64(len(chunk)) < s.TotalSize && int64(len(chunk)) < MinPartSize { return fmt.Errorf("S3 非末片不得小于 5 MiB") }
 parts := sortedParts(s.Parts)
 var preceding int64
 for i,p := range parts {
  if p.PartNumber != i+1 { return ErrInvalidState }
  if p.PartNumber == number {
   if preceding != offset || p.Size != int64(len(chunk)) || p.SHA256 != hash { return ErrConflict }
   return nil
  }
  preceding += p.Size
 }
 if number != len(parts)+1 || offset != preceding || offset != s.HashedBytes { return ErrInvalidState }
 next := *s
 if err := advanceHash(&next,chunk); err != nil { return err }
 resp,err := c.request(ctx,http.MethodPut,s.ObjectKey,url.Values{"partNumber":{strconv.Itoa(number)},"uploadId":{s.UploadID}},chunk,nil)
 if err != nil { return err }
 defer closeResponse(resp)
 if !successful(resp) { return responseError(resp) }
 etag := resp.Header.Get("ETag")
 if etag == "" { return ErrVerification }
 next.Parts=append(parts,Part{number,etag,int64(len(chunk)),hash})
 *s=next
 return nil
}

func (c *S3Client) listParts(ctx context.Context,s SessionState) ([]Part,error) {
 parts := []Part{}
 marker := 0
 for {
  q := url.Values{"uploadId":{s.UploadID},"max-parts":{"1000"}}
  if marker != 0 { q.Set("part-number-marker",strconv.Itoa(marker)) }
  resp,err := c.request(ctx,http.MethodGet,s.ObjectKey,q,nil,nil)
  if err != nil { return nil,err }
  if !successful(resp) { err=responseError(resp); closeResponse(resp); return nil,err }
  var out struct {
   Parts []struct { Number int `xml:"PartNumber"`; ETag string `xml:"ETag"`; Size int64 `xml:"Size"` } `xml:"Part"`
   Truncated bool `xml:"IsTruncated"`
   Next int `xml:"NextPartNumberMarker"`
  }
  err=xml.NewDecoder(io.LimitReader(resp.Body,4*1024*1024)).Decode(&out)
  closeResponse(resp)
  if err != nil { return nil,ErrVerification }
  for _,p := range out.Parts {
   if p.Number <= marker || p.Number > 10000 || p.ETag == "" || p.Size < 0 { return nil,ErrVerification }
   marker=p.Number
   item := Part{PartNumber:p.Number,ETag:p.ETag,Size:p.Size}
   for _,known := range s.Parts { if known.PartNumber == p.Number && known.ETag == p.ETag && known.Size == p.Size { item.SHA256=known.SHA256; break } }
   parts=append(parts,item)
  }
  if !out.Truncated { return parts,nil }
  if len(out.Parts)==0 || out.Next != marker { return nil,ErrVerification }
 }
}

func (c *S3Client) Inspect(ctx context.Context,s SessionState) (Inspection,error) {
 if err := validateState(s,"s3",c.scope()); err != nil { return Inspection{},err }
 if r,err := c.completed(ctx,s); err == nil { return Inspection{Exists:true,Completed:true,Parts:sortedParts(s.Parts),Receipt:&r},nil } else if err != ErrNotFound { return Inspection{},err }
 if s.UploadMode == "single_put" { return Inspection{RestartRequired:true},nil }
 if s.UploadMode != "multipart" || s.UploadID == "" { return Inspection{},ErrInvalidState }
 parts,err := c.listParts(ctx,s)
 if err == ErrNotFound {
  // 完成与 HEAD/ListParts 之间可能竞态，先再次核对对象再判断会话丢失。
  if r,e := c.completed(ctx,s); e == nil { return Inspection{Exists:true,Completed:true,Receipt:&r},nil } else if e != ErrNotFound { return Inspection{},e }
 }
 if err != nil { return Inspection{},err }
 return Inspection{Exists:true,Parts:parts},nil
}

func (c *S3Client) Finalize(ctx context.Context,s *SessionState,expectedSHA256 string) (RemoteReceipt,error) {
 if s == nil { return RemoteReceipt{},ErrInvalidState }
 if err := validateState(*s,"s3",c.scope()); err != nil { return RemoteReceipt{},err }
 if err := expectedHash(s,expectedSHA256); err != nil { return RemoteReceipt{},err }
 if r,err := c.completed(ctx,*s); err == nil { s.Completed=true; s.RemoteETag=r.ETag; return r,nil } else if err != ErrNotFound { return RemoteReceipt{},err }
 if s.UploadMode != "multipart" || s.UploadID == "" { return RemoteReceipt{},ErrVerification }
 remote,err := c.listParts(ctx,*s)
 if err != nil { return RemoteReceipt{},err }
 local := sortedParts(s.Parts)
 if len(remote)==0 || len(remote)!=len(local) { return RemoteReceipt{},ErrVerification }
 var total int64
 type manifestPart struct { Number int `xml:"PartNumber"`; ETag string `xml:"ETag"` }
 manifest := struct { XMLName xml.Name `xml:"CompleteMultipartUpload"`; Parts []manifestPart `xml:"Part"` }{}
 for i,p := range remote {
  l := local[i]
  if p.PartNumber != i+1 || p.PartNumber != l.PartNumber || p.ETag != l.ETag || p.Size != l.Size || l.SHA256 == "" || i < len(remote)-1 && p.Size < MinPartSize { return RemoteReceipt{},ErrVerification }
  total+=p.Size
  manifest.Parts=append(manifest.Parts,manifestPart{p.PartNumber,p.ETag})
 }
 if total != s.TotalSize { return RemoteReceipt{},ErrVerification }
 body,err := xml.Marshal(manifest)
 if err != nil { return RemoteReceipt{},err }
 resp,err := c.request(ctx,http.MethodPost,s.ObjectKey,url.Values{"uploadId":{s.UploadID}},body,http.Header{"Content-Type":{"application/xml"},"If-None-Match":{"*"}})
 if err != nil { return RemoteReceipt{},err }
 defer closeResponse(resp)
 if !successful(resp) { return RemoteReceipt{},responseError(resp) }
 var result struct { XMLName xml.Name; ETag string `xml:"ETag"` }
 if err=xml.NewDecoder(io.LimitReader(resp.Body,1024*1024)).Decode(&result); err != nil || result.XMLName.Local != "CompleteMultipartUploadResult" || result.ETag == "" { return RemoteReceipt{},ErrVerification }
 r,err := c.completed(ctx,*s)
 if err != nil { return RemoteReceipt{},err }
 s.Completed=true
 s.RemoteETag=r.ETag
 return r,nil
}

func (c *S3Client) Abort(ctx context.Context,s SessionState) error {
 if err := validateState(s,"s3",c.scope()); err != nil { return err }
 if s.UploadID == "" { return nil }
 resp,err := c.request(ctx,http.MethodDelete,s.ObjectKey,url.Values{"uploadId":{s.UploadID}},nil,nil)
 if err != nil { return err }
 defer closeResponse(resp)
 if resp.StatusCode == http.StatusNotFound || successful(resp) { return nil }
 return responseError(resp)
}
