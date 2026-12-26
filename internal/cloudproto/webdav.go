package cloudproto

import (
 "context"
 "encoding/hex"
 "encoding/xml"
 "fmt"
 "io"
 "net/http"
 "net/url"
 "path"
 "strconv"
 "strings"
 "sync"
)

type WebDAVConfig struct {
 Endpoint string
 Folder string
 Username string
 Password string
 AllowInsecureLocalTest bool
 ReadbackVerification bool
 HTTPClient *http.Client
}

type WebDAVClient struct {
 endpoint *url.URL
 username, password string
 readback bool
 client *http.Client
 mu sync.Mutex
 streams map[string]*davStream
}

type davStream struct { writer *io.PipeWriter; done chan davResult; cancel context.CancelFunc }
type davResult struct { etag string; err error }
type davObject struct { size int64; etag string; collection bool }

var _ Adapter = (*WebDAVClient)(nil)

func NewWebDAVClient(cfg WebDAVConfig) (*WebDAVClient,error) {
 u,err := ValidateEndpoint(cfg.Endpoint,cfg.AllowInsecureLocalTest)
 if err != nil { return nil,err }
 folder := strings.Trim(cfg.Folder,"/")
 if folder != "" { if err=validateKey(folder); err != nil { return nil,err }; u.Path += "/"+folder }
 return &WebDAVClient{endpoint:u,username:cfg.Username,password:cfg.Password,readback:cfg.ReadbackVerification,client:secureClient(cfg.HTTPClient),streams:make(map[string]*davStream)},nil
}
func (c *WebDAVClient) objectURL(key string) *url.URL {
 u := *c.endpoint
 if key != "" { u.Path += "/"+key } else { u.Path += "/" }
 u.RawPath=""
 return &u
}
func (c *WebDAVClient) scope() string { return c.endpoint.String() }
func (c *WebDAVClient) request(ctx context.Context,method,key string,body io.Reader,size int64,headers http.Header) (*http.Response,error) {
 req,err := http.NewRequestWithContext(ctx,method,c.objectURL(key).String(),body)
 if err != nil { return nil,err }
 if headers != nil { req.Header=headers.Clone() }
 if body != nil { req.ContentLength=size }
 if c.username != "" || c.password != "" { req.SetBasicAuth(c.username,c.password) }
 return doRequest(c.client,req)
}

const propfindBody = `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:getcontentlength/><d:getetag/><d:resourcetype/></d:prop></d:propfind>`

func (c *WebDAVClient) propfind(ctx context.Context,key string) (davObject,error) {
 resp,err := c.request(ctx,"PROPFIND",key,strings.NewReader(propfindBody),int64(len(propfindBody)),http.Header{"Depth":{"0"},"Content-Type":{"application/xml; charset=utf-8"}})
 if err != nil { return davObject{},err }
 defer closeResponse(resp)
 if resp.StatusCode != http.StatusMultiStatus { if !successful(resp) { return davObject{},responseError(resp) }; return davObject{},ErrVerification }
 var multi struct {
  Responses []struct {
   Href string `xml:"href"`
   Status string `xml:"status"`
   Props []struct {
    Status string `xml:"status"`
    Prop struct { Length *int64 `xml:"getcontentlength"`; ETag string `xml:"getetag"`; Type struct { Collection *struct{} `xml:"collection"` } `xml:"resourcetype"` } `xml:"prop"`
   } `xml:"propstat"`
  } `xml:"response"`
 }
 if err=xml.NewDecoder(io.LimitReader(resp.Body,1024*1024)).Decode(&multi); err != nil { return davObject{},ErrVerification }
 target := c.objectURL(key)
 for _,item := range multi.Responses {
  href,err := url.Parse(item.Href)
  if err != nil { continue }
  href=target.ResolveReference(href)
  if !strings.EqualFold(href.Host,target.Host) || href.Scheme != target.Scheme || strings.TrimRight(href.Path,"/") != strings.TrimRight(target.Path,"/") { continue }
  if davStatus(item.Status)==404 { return davObject{},ErrNotFound }
  object:=davObject{size:-1}
  found:=false
  for _,p := range item.Props {
   status:=davStatus(p.Status)
   if status < 200 || status >= 300 { continue }
   found=true
   if p.Prop.Length != nil { object.size=*p.Prop.Length }
   if p.Prop.ETag != "" { object.etag=p.Prop.ETag }
   if p.Prop.Type.Collection != nil { object.collection=true }
  }
  if !found { return davObject{},ErrVerification }
  return object,nil
 }
 return davObject{},ErrVerification
}
func davStatus(status string) int { fields:=strings.Fields(status); if len(fields)<2 { return 0 }; n,_:=strconv.Atoi(fields[1]); return n }
func (c *WebDAVClient) head(ctx context.Context,key string) (davObject,error) {
 resp,err := c.request(ctx,http.MethodHead,key,nil,0,nil)
 if err != nil { return davObject{},err }
 defer closeResponse(resp)
 if successful(resp) {
  size,e:=strconv.ParseInt(resp.Header.Get("Content-Length"),10,64)
  if e==nil && size>=0 { return davObject{size:size,etag:resp.Header.Get("ETag")},nil }
  return c.propfind(ctx,key)
 }
 if resp.StatusCode==http.StatusMethodNotAllowed || resp.StatusCode==http.StatusNotImplemented { return c.propfind(ctx,key) }
 return davObject{},responseError(resp)
}

func (c *WebDAVClient) Probe(ctx context.Context) (ProbeResult,error) {
 result:=ProbeResult{UploadMode:"stream_put",Capabilities:[]string{}}
 resp,err:=c.request(ctx,http.MethodOptions,"",nil,0,nil)
 if err!=nil { return result,err }
 if !successful(resp) { err=responseError(resp); closeResponse(resp); return result,err }
 dav:=resp.Header.Get("DAV")
 allowed:=map[string]bool{}
 for _,v:=range resp.Header.Values("Allow") { for _,method:=range strings.Split(v,",") { allowed[strings.ToUpper(strings.TrimSpace(method))]=true } }
 closeResponse(resp)
 if dav=="" || !allowed["PUT"] { return result,fmt.Errorf("端点未声明 DAV 和 PUT 能力") }
 folder,err:=c.propfind(ctx,"")
 if err!=nil { return result,err }
 if !folder.collection { return result,fmt.Errorf("WebDAV 目标不是目录") }
 result.OK=true
 result.Capabilities=[]string{"known_length_put","propfind"}
 if allowed["MOVE"] { result.Capabilities=append(result.Capabilities,"move_no_overwrite"); result.UploadMode="temp_put_move" }
 if allowed["MKCOL"] { result.Capabilities=append(result.Capabilities,"mkcol") }
 if c.readback { result.Capabilities=append(result.Capabilities,"sha256_readback") }
 result.Detail="能力基于 OPTIONS 声明；写入使用已知长度流式 PUT，中断需从头重传；发布后核验大小"
 return result,nil
}

func (c *WebDAVClient) ensureParents(ctx context.Context,key string) error {
 segments:=strings.Split(key,"/")
 for i:=1;i<len(segments);i++ {
  folder:=strings.Join(segments[:i],"/")
  obj,err:=c.propfind(ctx,folder)
  if err==nil { if !obj.collection { return ErrConflict }; continue }
  if err!=ErrNotFound { return err }
  resp,err:=c.request(ctx,"MKCOL",folder,nil,0,nil)
  if err!=nil { return err }
  code:=resp.StatusCode
  closeResponse(resp)
  if code==http.StatusCreated { continue }
  if code==http.StatusMethodNotAllowed {
   obj,err=c.propfind(ctx,folder)
   if err==nil && obj.collection { continue }
  }
  return fmt.Errorf("创建 WebDAV 父目录失败: HTTP %d",code)
 }
 return nil
}

func (c *WebDAVClient) Begin(ctx context.Context,key string,totalSize int64) (SessionState,error) {
 s,err:=newState("webdav",c.scope(),key,totalSize)
 if err!=nil { return s,err }
 probe,err:=c.Probe(ctx)
 if err!=nil { return s,err }
 if _,err=c.head(ctx,key); err==nil { return s,ErrConflict } else if err!=ErrNotFound { return s,err }
 if err=c.ensureParents(ctx,key); err!=nil { return s,err }
 s.UploadMode=probe.UploadMode
 if s.UploadMode=="temp_put_move" { dir:=path.Dir(key); s.TempKey=".tgdl_tmp_"+s.SessionID; if dir!="." { s.TempKey=dir+"/"+s.TempKey } }
 return s,nil
}
func (c *WebDAVClient) validate(s SessionState) error {
 if err:=validateState(s,"webdav",c.scope()); err!=nil { return err }
 if s.UploadMode=="stream_put" && s.TempKey=="" { return nil }
 if s.UploadMode!="temp_put_move" { return ErrInvalidState }
 want:=".tgdl_tmp_"+s.SessionID
 if dir:=path.Dir(s.ObjectKey); dir!="." { want=dir+"/"+want }
 if s.TempKey!=want { return ErrInvalidState }
 return nil
}
func (c *WebDAVClient) removeStream(id string) { c.mu.Lock(); delete(c.streams,id); c.mu.Unlock() }
func (c *WebDAVClient) WritePart(ctx context.Context,s *SessionState,number int,offset int64,chunk []byte) error {
 if s==nil { return ErrInvalidState }
 if err:=c.validate(*s); err!=nil { return err }
 if s.Completed || number<1 || offset<0 || offset!=s.HashedBytes || offset>s.TotalSize || int64(len(chunk))>s.TotalSize-offset || len(chunk)==0 && s.TotalSize!=0 { return ErrInvalidState }
 c.mu.Lock(); stream:=c.streams[s.SessionID]; c.mu.Unlock()
 if stream==nil {
  if offset!=0 { return ErrRestartRequired }
  if _,err:=c.head(ctx,s.ObjectKey); err==nil { return ErrConflict } else if err!=ErrNotFound { return err }
  key:=s.ObjectKey
  if s.TempKey!="" { key=s.TempKey }
  reader,writer:=io.Pipe()
  uploadCtx,cancel:=context.WithCancel(ctx)
  stream=&davStream{writer:writer,done:make(chan davResult,1),cancel:cancel}
  c.mu.Lock(); c.streams[s.SessionID]=stream; c.mu.Unlock()
  totalSize:=s.TotalSize
  go func() {
   defer cancel()
   defer reader.Close()
   var body io.Reader=reader
   if totalSize==0 { body=http.NoBody }
   resp,err:=c.request(uploadCtx,http.MethodPut,key,body,totalSize,http.Header{"If-None-Match":{"*"},"Content-Type":{"application/octet-stream"}})
   result:=davResult{err:err}
   if err==nil { if !successful(resp) { result.err=responseError(resp) } else { result.etag=resp.Header.Get("ETag") }; closeResponse(resp) }
   _=reader.CloseWithError(result.err)
   stream.done<-result
  }()
 }
 next:=*s
 if err:=advanceHash(&next,chunk); err!=nil { stream.cancel(); _=stream.writer.CloseWithError(err); c.removeStream(s.SessionID); return err }
 // 最后请求的响应可能丢失，先保留整文件摘要，供 Inspect 回读核对。
 *s=next
 stop:=context.AfterFunc(ctx,func(){ stream.cancel(); _=stream.writer.CloseWithError(ctx.Err()) })
 defer stop()
 if len(chunk)>0 {
  if _,err:=stream.writer.Write(chunk); err!=nil {
   stream.cancel(); _=stream.writer.CloseWithError(err); c.removeStream(s.SessionID)
   result:=<-stream.done
   if result.err!=nil { return contextError(ctx,result.err) }
   return contextError(ctx,err)
  }
 }
 if s.HashedBytes<s.TotalSize { return nil }
 _=stream.writer.Close()
 result:=<-stream.done
 c.removeStream(s.SessionID)
 if result.err!=nil { return contextError(ctx,result.err) }
 s.RemoteETag=result.etag
 key:=s.ObjectKey
 if s.TempKey!="" { key=s.TempKey }
 obj,err:=c.verify(ctx,key,*s,false)
 if err!=nil { return err }
 s.RemoteETag=obj.etag
 s.Parts=[]Part{{PartNumber:1,ETag:obj.etag,Size:s.TotalSize,SHA256:s.SHA256}}
 return nil
}

func (c *WebDAVClient) verify(ctx context.Context,key string,s SessionState,identity bool) (davObject,error) {
 obj,err:=c.head(ctx,key)
 if err!=nil { return obj,err }
 if obj.collection || obj.size!=s.TotalSize { return obj,ErrVerification }
 if c.readback {
  resp,err:=c.request(ctx,http.MethodGet,key,nil,0,nil)
  if err!=nil { return obj,err }
  defer closeResponse(resp)
  if resp.StatusCode!=http.StatusOK { return obj,responseError(resp) }
  h,err:=restoreHash(SessionState{})
  if err!=nil { return obj,err }
  n,err:=io.Copy(h,io.LimitReader(resp.Body,s.TotalSize+1))
  if err!=nil || n!=s.TotalSize || s.SHA256=="" || hex.EncodeToString(h.Sum(nil))!=s.SHA256 { return obj,ErrVerification }
 } else if identity && (s.RemoteETag=="" || strings.HasPrefix(s.RemoteETag,"W/") || obj.etag!=s.RemoteETag) { return obj,ErrVerification }
 return obj,nil
}

func (c *WebDAVClient) Inspect(ctx context.Context,s SessionState) (Inspection,error) {
 if err:=c.validate(s); err!=nil { return Inspection{},err }
 obj,err:=c.verify(ctx,s.ObjectKey,s,true)
 if err==nil {
  r:=c.receipt(s,obj.etag)
  return Inspection{Exists:true,Completed:true,Receipt:&r,Parts:sortedParts(s.Parts)},nil
 }
 if err!=ErrNotFound { return Inspection{},err }
 if s.TempKey=="" { return Inspection{RestartRequired:true},nil }
 obj,err=c.verify(ctx,s.TempKey,s,true)
 if err==ErrNotFound { return Inspection{RestartRequired:true},nil }
 if err!=nil { return Inspection{Exists:true,RestartRequired:true},err }
 return Inspection{Exists:true,Parts:[]Part{{PartNumber:1,ETag:obj.etag,Size:s.TotalSize,SHA256:s.SHA256}}},nil
}
func (c *WebDAVClient) receipt(s SessionState,etag string) RemoteReceipt {
 r:=receipt(s,etag)
 if !c.readback { r.SHA256=""; r.ChecksumKind="size" }
 return r
}

func (c *WebDAVClient) Finalize(ctx context.Context,s *SessionState,expectedSHA256 string) (RemoteReceipt,error) {
 if s==nil { return RemoteReceipt{},ErrInvalidState }
 if err:=c.validate(*s); err!=nil { return RemoteReceipt{},err }
 if err:=expectedHash(s,expectedSHA256); err!=nil { return RemoteReceipt{},err }
 if obj,err:=c.verify(ctx,s.ObjectKey,*s,true); err==nil {
  s.Completed=true; s.RemoteETag=obj.etag
  return c.receipt(*s,obj.etag),nil
 } else if err!=ErrNotFound { return RemoteReceipt{},err }
 if s.TempKey=="" { return RemoteReceipt{},ErrVerification }
 obj,err:=c.verify(ctx,s.TempKey,*s,true)
 if err!=nil { return RemoteReceipt{},err }
 s.RemoteETag=obj.etag
 resp,err:=c.request(ctx,"MOVE",s.TempKey,nil,0,http.Header{"Destination":{c.objectURL(s.ObjectKey).String()},"Overwrite":{"F"}})
 if err!=nil { return RemoteReceipt{},err }
 defer closeResponse(resp)
 if !successful(resp) { return RemoteReceipt{},responseError(resp) }
 obj,err=c.verify(ctx,s.ObjectKey,*s,true)
 if err!=nil { return RemoteReceipt{},err }
 s.Completed=true
 s.RemoteETag=obj.etag
 return c.receipt(*s,obj.etag),nil
}

func (c *WebDAVClient) Abort(ctx context.Context,s SessionState) error {
 if err:=c.validate(s); err!=nil { return err }
 c.mu.Lock(); stream:=c.streams[s.SessionID]; delete(c.streams,s.SessionID); c.mu.Unlock()
 if stream!=nil { stream.cancel(); _=stream.writer.CloseWithError(context.Canceled); <-stream.done }
 // 无 MOVE 模式不能证明最终路径仍属于本次上传，因此绝不自动删除最终对象。
 if s.TempKey=="" { return nil }
 resp,err:=c.request(ctx,http.MethodDelete,s.TempKey,nil,0,nil)
 if err!=nil { return err }
 defer closeResponse(resp)
 if successful(resp) || resp.StatusCode==http.StatusNotFound { return nil }
 return responseError(resp)
}
