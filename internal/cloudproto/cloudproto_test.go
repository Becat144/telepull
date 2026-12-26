package cloudproto

import (
 "bytes"
 "context"
 "crypto/hmac"
 "crypto/sha256"
 "encoding/hex"
 "encoding/json"
 "encoding/xml"
 "errors"
 "fmt"
 "io"
 "net"
 "net/http"
 "net/http/httptest"
 "net/url"
 "sort"
 "strconv"
 "strings"
 "sync"
 "sync/atomic"
 "testing"
 "time"
)

func must(t *testing.T,err error) { t.Helper(); if err!=nil { t.Fatal(err) } }
func roundtripState(t *testing.T,s SessionState) SessionState { t.Helper(); b,e:=json.Marshal(s); must(t,e); var out SessionState; must(t,json.Unmarshal(b,&out)); return out }
func testSHA(data []byte) string { h:=sha256.Sum256(data); return hex.EncodeToString(h[:]) }

func verifySignature(r *http.Request,body []byte,region,secret string) error {
 auth:=r.Header.Get("Authorization")
 if !strings.HasPrefix(auth,"AWS4-HMAC-SHA256 ") { return fmt.Errorf("签名算法缺失") }
 fields:=map[string]string{}
 for _,v:=range strings.Split(strings.TrimPrefix(auth,"AWS4-HMAC-SHA256 "),", ") { pair:=strings.SplitN(v,"=",2); if len(pair)!=2 { return fmt.Errorf("签名字段无效") }; fields[pair[0]]=pair[1] }
 credentials:=strings.Split(fields["Credential"],"/")
 if len(credentials)!=5 || credentials[0]!="test-access" || credentials[2]!=region || credentials[3]!="s3" || credentials[4]!="aws4_request" { return fmt.Errorf("签名范围不匹配") }
 payload:=testSHA(body)
 if payload!=r.Header.Get("X-Amz-Content-Sha256") { return fmt.Errorf("负载摘要不匹配") }
 signed:=strings.Split(fields["SignedHeaders"],";")
 if !sort.StringsAreSorted(signed) || !strings.Contains(";"+fields["SignedHeaders"]+";",";host;") { return fmt.Errorf("签名头不规范") }
 var headers strings.Builder
 for _,key:=range signed {
  value:=r.Header.Get(key)
  if key=="host" { value=r.Host }
  headers.WriteString(key+":"+strings.Join(strings.Fields(value)," ")+"\n")
 }
 pathSegments:=strings.Split(r.URL.Path,"/")
 for i,v:=range pathSegments { pathSegments[i]=strings.ReplaceAll(url.QueryEscape(v),"+","%20") }
 uri:=strings.Join(pathSegments,"/")
 query:=strings.ReplaceAll(r.URL.Query().Encode(),"+","%20")
 canonical:=r.Method+"\n"+uri+"\n"+query+"\n"+headers.String()+"\n"+fields["SignedHeaders"]+"\n"+payload
 stamp:=r.Header.Get("X-Amz-Date")
 if len(stamp)!=16 || stamp[:8]!=credentials[1] { return fmt.Errorf("签名日期不匹配") }
 scope:=strings.Join(credentials[1:],"/")
 message:="AWS4-HMAC-SHA256\n"+stamp+"\n"+scope+"\n"+testSHA([]byte(canonical))
 mac:=func(key []byte,message string) []byte { h:=hmac.New(sha256.New,key); _,_=h.Write([]byte(message)); return h.Sum(nil) }
 key:=[]byte("AWS4"+secret)
 for _,value:=range credentials[1:] { key=mac(key,value) }
 want:=hex.EncodeToString(mac(key,message))
 if !hmac.Equal([]byte(want),[]byte(fields["Signature"])) { return fmt.Errorf("签名不匹配，规范请求为 %q",canonical) }
 return nil
}

type mockObject struct { data []byte; etag,session,sha string }
type mockUpload struct { key,session string; parts map[int]mockObject }
type mockS3 struct {
 t *testing.T
 mu sync.Mutex
 server *httptest.Server
 objects map[string]mockObject
 uploads map[string]*mockUpload
 putCounts map[int]int
 creates,completes int
 failPart,losePart int
 loseComplete,loseSingle,embeddedError,paginate,virtual bool
 raceComplete,raceSingle bool
}
func newMockS3(t *testing.T) *mockS3 {
 m:=&mockS3{t:t,objects:map[string]mockObject{},uploads:map[string]*mockUpload{},putCounts:map[int]int{}}
 m.server=httptest.NewServer(http.HandlerFunc(m.serve)); t.Cleanup(m.server.Close); return m
}
func (m *mockS3) client(t *testing.T,virtual bool) *S3Client {
 t.Helper()
 transport:=http.DefaultTransport.(*http.Transport).Clone()
 transport.DialContext=func(ctx context.Context,network,address string)(net.Conn,error) { return (&net.Dialer{}).DialContext(ctx,network,m.server.Listener.Addr().String()) }
 t.Cleanup(transport.CloseIdleConnections)
 c,e:=NewS3Client(S3Config{Endpoint:m.server.URL,Region:"test-region-1",Bucket:"bucket",AccessKey:"test-access",SecretKey:"test-secret",SessionToken:"test-token",PathStyle:!virtual,AllowInsecureLocalTest:true,HTTPClient:&http.Client{Transport:transport,Timeout:5*time.Second}})
 must(t,e); m.virtual=virtual; return c
}
func loseResponse(w http.ResponseWriter) { conn,_,err:=w.(http.Hijacker).Hijack(); if err==nil { _=conn.Close() } }
func xmlReply(w http.ResponseWriter,v any) { w.Header().Set("Content-Type","application/xml"); _=xml.NewEncoder(w).Encode(v) }
func (m *mockS3) serve(w http.ResponseWriter,r *http.Request) {
 body,err:=io.ReadAll(r.Body)
 if err!=nil { http.Error(w,"读取失败",400); return }
 if err=verifySignature(r,body,"test-region-1","test-secret"); err!=nil { m.t.Error(err); http.Error(w,"签名失败",403); return }
 if r.Header.Get("X-Amz-Security-Token")!="test-token" { m.t.Error("缺少临时凭据令牌") }
 m.mu.Lock(); defer m.mu.Unlock()
 key:=strings.TrimPrefix(r.URL.Path,"/bucket/")
 if m.virtual { key=strings.TrimPrefix(r.URL.Path,"/"); if !strings.HasPrefix(r.Host,"bucket.") { m.t.Error("虚拟主机桶名缺失") } }
 q:=r.URL.Query()
 if r.Method==http.MethodHead {
  if r.URL.Path=="/bucket" || m.virtual && r.URL.Path=="/" { w.Header().Set("Content-Length","0"); return }
  o,ok:=m.objects[key]; if !ok { w.WriteHeader(404); return }
  w.Header().Set("Content-Length",strconv.Itoa(len(o.data))); w.Header().Set("ETag",o.etag); w.Header().Set("X-Amz-Meta-Tgdl-Session",o.session); w.Header().Set("X-Amz-Meta-Tgdl-Sha256",o.sha); return
 }
 if r.Method==http.MethodPost && q.Has("uploads") {
  m.creates++; id:=fmt.Sprintf("upload /+?& %d",m.creates)
  m.uploads[id]=&mockUpload{key:key,session:r.Header.Get("X-Amz-Meta-Tgdl-Session"),parts:map[int]mockObject{}}
  xmlReply(w,struct { XMLName xml.Name `xml:"InitiateMultipartUploadResult"`; ID string `xml:"UploadId"` }{ID:id}); return
 }
 if r.Method==http.MethodPut && q.Get("uploadId")=="" {
  if r.Header.Get("If-None-Match")!="*" { m.t.Error("单 PUT 没有禁止覆盖条件") }
  if m.raceSingle { m.objects[key]=mockObject{data:[]byte("original"),etag:"original"}; m.raceSingle=false }
  if _,ok:=m.objects[key];ok { w.WriteHeader(412); return }
  o:=mockObject{data:body,etag:`"single"`,session:r.Header.Get("X-Amz-Meta-Tgdl-Session"),sha:r.Header.Get("X-Amz-Meta-Tgdl-Sha256")}; m.objects[key]=o
  if m.loseSingle { m.loseSingle=false; loseResponse(w); return }
  w.Header().Set("ETag",o.etag); return
 }
 upload,ok:=m.uploads[q.Get("uploadId")]
 if !ok || upload.key!=key { w.WriteHeader(404); return }
 switch r.Method {
 case http.MethodPut:
  number,_:=strconv.Atoi(q.Get("partNumber")); m.putCounts[number]++
  if m.failPart==number { m.failPart=0; w.WriteHeader(503); return }
  etag:=fmt.Sprintf(`"part-%d-%s"`,number,testSHA(body)[:12])
  upload.parts[number]=mockObject{data:body,etag:etag}
  if m.losePart==number { m.losePart=0; loseResponse(w); return }
  w.Header().Set("ETag",etag)
 case http.MethodGet:
  marker,_:=strconv.Atoi(q.Get("part-number-marker"))
  numbers:=[]int{}; for n:=range upload.parts { if n>marker { numbers=append(numbers,n) } }; sort.Ints(numbers)
  out:=struct { XMLName xml.Name `xml:"ListPartsResult"`; Parts []struct { Number int `xml:"PartNumber"`; ETag string `xml:"ETag"`; Size int `xml:"Size"` } `xml:"Part"`; Truncated bool `xml:"IsTruncated"`; Next int `xml:"NextPartNumberMarker"` }{}
  if m.paginate && len(numbers)>1 { numbers=numbers[:1]; out.Truncated=true }
  for _,n:=range numbers { p:=upload.parts[n]; out.Parts=append(out.Parts,struct { Number int `xml:"PartNumber"`; ETag string `xml:"ETag"`; Size int `xml:"Size"` }{n,p.etag,len(p.data)}); out.Next=n }
  xmlReply(w,out)
 case http.MethodPost:
  m.completes++
  if r.Header.Get("If-None-Match")!="*" { m.t.Error("分片完成没有禁止覆盖条件") }
  if m.raceComplete { m.objects[key]=mockObject{data:[]byte("original"),etag:"original"}; m.raceComplete=false }
  if _,ok:=m.objects[key];ok { w.WriteHeader(412); return }
  if m.embeddedError { _,_=io.WriteString(w,"<Error><Code>InternalError</Code></Error>"); return }
  var manifest struct { Parts []struct { Number int `xml:"PartNumber"`; ETag string `xml:"ETag"` } `xml:"Part"` }
  if xml.Unmarshal(body,&manifest)!=nil { w.WriteHeader(400); return }
  var data []byte
  for _,p:=range manifest.Parts { remote,ok:=upload.parts[p.Number]; if !ok || remote.etag!=p.ETag { m.t.Error("提交了未经核验的分片清单"); w.WriteHeader(400); return }; data=append(data,remote.data...) }
  etag:=fmt.Sprintf(`"multipart-%d"`,len(manifest.Parts))
  m.objects[key]=mockObject{data:data,etag:etag,session:upload.session}; delete(m.uploads,q.Get("uploadId"))
  if m.loseComplete { m.loseComplete=false; loseResponse(w); return }
  xmlReply(w,struct { XMLName xml.Name `xml:"CompleteMultipartUploadResult"`; ETag string `xml:"ETag"` }{ETag:etag})
 case http.MethodDelete: delete(m.uploads,q.Get("uploadId")); w.WriteHeader(204)
 default: w.WriteHeader(405)
 }
}

func TestValidateEndpoint(t *testing.T) {
 for _,tc:=range []struct { raw string; local,ok bool }{
  {"https://storage.example.test/dav",false,true},{"http://storage.example.test",false,false},{"http://storage.example.test",true,false},{"http://127.0.0.1:9000",true,true},{"http://[::1]:9000",true,true},{"http://localhost:9000",true,true},{"http://127.0.0.1",false,false},{"https://user:secret@example.test",false,false},{"https://example.test/?token=secret",false,false},{"https://example.test/#fragment",false,false},{"https://example.test/a/../b",false,false},{"https://example.test/%2e%2e/b",false,false},{"ftp://127.0.0.1",true,false},{"/relative",true,false},
 } { t.Run(tc.raw,func(t *testing.T){ _,err:=ValidateEndpoint(tc.raw,tc.local); if (err==nil)!=tc.ok { t.Fatalf("ok=%v err=%v",tc.ok,err) } }) }
}

func TestS3MultipartRetryRestoreAndLostCompletion(t *testing.T) {
 ctx:=context.Background(); m:=newMockS3(t); c:=m.client(t,false); m.failPart=2; m.paginate=true; m.loseComplete=true
 probe,e:=c.Probe(ctx); must(t,e); if !probe.OK { t.Fatal("探测失败") }
 first:=bytes.Repeat([]byte("x"),int(MinPartSize)); last:=[]byte("tail")
 all:=append(append([]byte(nil),first...),last...)
 s,e:=c.Begin(ctx,"目录/space +%&?.bin",int64(len(all))); must(t,e)
 must(t,c.WritePart(ctx,&s,1,0,first))
 if e=c.WritePart(ctx,&s,2,MinPartSize,last);e==nil { t.Fatal("应报告中途分片失败") }
 if len(s.Parts)!=1 || s.HashedBytes!=MinPartSize { t.Fatal("失败分片被记为已确认") }
 s=roundtripState(t,s)
 inspection,e:=c.Inspect(ctx,s); must(t,e); if len(inspection.Parts)!=1 || inspection.Parts[0].SHA256!=testSHA(first) { t.Fatal("重启后无法核对已确认分片") }
 must(t,c.WritePart(ctx,&s,2,MinPartSize,last))
 if _,e=c.Finalize(ctx,&s,testSHA(all));e==nil { t.Fatal("应模拟完成响应丢失") }
 s=roundtripState(t,s)
 inspection,e=c.Inspect(ctx,s); must(t,e)
 if !inspection.Completed || inspection.Receipt.SHA256!=testSHA(all) { t.Fatal("未发现已完成对象") }
 r,e:=c.Finalize(ctx,&s,testSHA(all)); must(t,e)
 if r.ChecksumKind!="sha256" || r.ETag==r.SHA256 || !s.Completed { t.Fatal("错误使用 multipart ETag 作为摘要") }
 m.mu.Lock(); defer m.mu.Unlock()
 if m.putCounts[1]!=1 || m.putCounts[2]!=2 || m.completes!=1 { t.Fatalf("不应重复提交: %#v %d",m.putCounts,m.completes) }
 if !bytes.Equal(m.objects[s.ObjectKey].data,all) { t.Fatal("远端内容损坏") }
}

func TestS3LostPartResponse(t *testing.T) {
 m:=newMockS3(t); c:=m.client(t,false); m.losePart=1; ctx:=context.Background()
 b:=bytes.Repeat([]byte("a"),int(MinPartSize)); s,e:=c.Begin(ctx,"file",MinPartSize+1); must(t,e)
 if c.WritePart(ctx,&s,1,0,b)==nil { t.Fatal("应丢失分片响应") }
 in,e:=c.Inspect(ctx,s); must(t,e)
 if len(in.Parts)!=1 || in.Parts[0].SHA256!="" || len(s.Parts)!=0 { t.Fatal("未确认的摘要不得凭空重建") }
 must(t,c.WritePart(ctx,&s,1,0,b)); must(t,c.WritePart(ctx,&s,2,MinPartSize,[]byte("z")))
 _,e=c.Finalize(ctx,&s,testSHA(append(b,'z'))); must(t,e)
}

func TestS3SmallPutVirtualHostAndLostResponse(t *testing.T) {
 for _,virtual:=range []bool{false,true} { t.Run(fmt.Sprint(virtual),func(t *testing.T){
  m:=newMockS3(t); c:=m.client(t,virtual); m.loseSingle=true; ctx:=context.Background(); b:=[]byte("内容")
  s,e:=c.Begin(ctx,"文件 +%.txt",int64(len(b))); must(t,e)
  if c.WritePart(ctx,&s,1,0,b)==nil { t.Fatal("应丢失 PUT 响应") }
  in,e:=c.Inspect(ctx,roundtripState(t,s)); must(t,e); if !in.Completed { t.Fatal("无法核对已成功的 PUT") }
  must(t,c.WritePart(ctx,&s,1,0,b)); r,e:=c.Finalize(ctx,&s,testSHA(b)); must(t,e)
  if r.SHA256!=testSHA(b) || r.Size!=int64(len(b)) { t.Fatal("回执不正确") }
  if _,e=c.Begin(ctx,s.ObjectKey,s.TotalSize);!errors.Is(e,ErrConflict) { t.Fatal("允许覆盖已有对象") }
 }) }
}

func TestS3ConflictsAndManifestValidation(t *testing.T) {
 for _,mode:=range []string{"existing","single_race","complete_race","etag_changed","missing_part","wrong_hash","embedded_error"} { t.Run(mode,func(t *testing.T){
  m:=newMockS3(t); c:=m.client(t,false); ctx:=context.Background()
  if mode=="existing" { m.objects["file"]=mockObject{data:[]byte("old")}; _,e:=c.Begin(ctx,"file",3); if !errors.Is(e,ErrConflict) { t.Fatal(e) }; return }
  if mode=="single_race" { s,e:=c.Begin(ctx,"file",3); must(t,e); m.raceSingle=true; if e=c.WritePart(ctx,&s,1,0,[]byte("new"));!errors.Is(e,ErrConflict) { t.Fatal(e) }; m.mu.Lock(); defer m.mu.Unlock(); if string(m.objects["file"].data)!="original" { t.Fatal("覆盖了原对象") }; return }
  b:=bytes.Repeat([]byte("x"),int(MinPartSize)); s,e:=c.Begin(ctx,"file",MinPartSize+1); must(t,e); must(t,c.WritePart(ctx,&s,1,0,b)); must(t,c.WritePart(ctx,&s,2,MinPartSize,[]byte("z")))
  hash:=testSHA(append(b,'z'))
  m.mu.Lock()
  switch mode { case "complete_race":m.raceComplete=true; case "etag_changed":p:=m.uploads[s.UploadID].parts[1];p.etag="changed";m.uploads[s.UploadID].parts[1]=p; case "missing_part":delete(m.uploads[s.UploadID].parts,1); case "wrong_hash":hash=strings.Repeat("0",64); case "embedded_error":m.embeddedError=true }
  m.mu.Unlock()
  _,e=c.Finalize(ctx,&s,hash)
  if e==nil || s.Completed { t.Fatal("错误地报告上传完成") }
  if mode=="complete_race" && !errors.Is(e,ErrConflict) { t.Fatal(e) }
  if mode=="etag_changed" || mode=="missing_part" || mode=="wrong_hash" { m.mu.Lock(); n:=m.completes; m.mu.Unlock(); if n!=0 { t.Fatal("不应提交错误清单") } }
 }) }
}

func TestS3AbortAndInputValidation(t *testing.T) {
 m:=newMockS3(t); c:=m.client(t,false); ctx:=context.Background()
 for _,key:=range []string{"../escape","/absolute","a//b","a/./b","a\\b"} { if _,e:=c.Begin(ctx,key,1);e==nil { t.Fatalf("允许非法路径 %s",key) } }
 if _,e:=c.Begin(ctx,"file",-1);e==nil { t.Fatal("允许未知长度") }
 s,e:=c.Begin(ctx,"file",MinPartSize+1); must(t,e)
 if c.WritePart(ctx,&s,1,0,[]byte("short"))==nil { t.Fatal("允许非末片不足 5 MiB") }
 if c.WritePart(ctx,&s,2,0,bytes.Repeat([]byte("x"),int(MinPartSize)))==nil { t.Fatal("允许分片序号跳跃") }
 must(t,c.Abort(ctx,s)); must(t,c.Abort(ctx,s))
 if _,e=c.Inspect(ctx,s);!errors.Is(e,ErrNotFound) { t.Fatal(e) }
 s.Scope+="wrong"; if c.Abort(ctx,s)==nil { t.Fatal("允许跨端点操作会话") }
}

type mockDAV struct {
 t *testing.T
 mu sync.Mutex
 server *httptest.Server
 objects map[string]mockObject
 folders map[string]bool
 move bool
 noHead,noLength,noETag,weakETag,losePut,loseMove,raceMove,racePut,corruptGet bool
 puts,moves,mkcols int
}
func newMockDAV(t *testing.T,move bool) *mockDAV {
 m:=&mockDAV{t:t,objects:map[string]mockObject{},folders:map[string]bool{"/dav":true},move:move}
 m.server=httptest.NewServer(http.HandlerFunc(m.serve)); t.Cleanup(m.server.Close); return m
}
func (m *mockDAV) client(t *testing.T,readback bool) *WebDAVClient { t.Helper(); c,e:=NewWebDAVClient(WebDAVConfig{Endpoint:m.server.URL,Folder:"dav",Username:"user",Password:"password",AllowInsecureLocalTest:true,ReadbackVerification:readback,HTTPClient:&http.Client{Timeout:5*time.Second}}); must(t,e); return c }
func (m *mockDAV) serve(w http.ResponseWriter,r *http.Request) {
 user,password,ok:=r.BasicAuth(); if !ok || user!="user" || password!="password" { m.t.Error("WebDAV 凭据不正确"); w.WriteHeader(401); return }
 var body []byte
 if r.Method==http.MethodPut { var err error; body,err=io.ReadAll(r.Body); if err!=nil { w.WriteHeader(400); return }; if r.ContentLength!=int64(len(body)) || len(r.TransferEncoding)!=0 { m.t.Error("PUT 没有明确 Content-Length") } }
 m.mu.Lock(); defer m.mu.Unlock()
 key:=strings.TrimRight(r.URL.Path,"/"); o,exists:=m.objects[key]
 etag:=o.etag; if m.noETag { etag="" }; if m.weakETag { etag="W/"+etag }
 switch r.Method {
 case http.MethodOptions:
  w.Header().Set("DAV","1, 2"); allow:="OPTIONS, HEAD, GET, PROPFIND, PUT, MKCOL, DELETE"; if m.move { allow+=", MOVE" }; w.Header().Set("Allow",allow)
 case http.MethodHead:
  if m.noHead { w.WriteHeader(405); return }; if !exists { w.WriteHeader(404); return }
  if !m.noLength { w.Header().Set("Content-Length",strconv.Itoa(len(o.data))) }; w.Header().Set("ETag",etag); w.WriteHeader(200)
 case "PROPFIND":
  if r.Header.Get("Depth")!="0" { m.t.Error("PROPFIND 必须是 Depth: 0") }
  if !exists && !m.folders[key] { w.WriteHeader(404); return }
  resource:="<d:resourcetype/>"; if m.folders[key] { resource="<d:resourcetype><d:collection/></d:resourcetype>" }
  length:=""; if !m.noLength && exists { length=fmt.Sprintf("<d:getcontentlength>%d</d:getcontentlength>",len(o.data)) }
  escaped:=func(s string) string { var b bytes.Buffer; _=xml.EscapeText(&b,[]byte(s));return b.String() }
  w.Header().Set("Content-Type","application/xml"); w.WriteHeader(207)
  _,_=fmt.Fprintf(w,`<d:multistatus xmlns:d="DAV:"><d:response><d:href>%s</d:href><d:propstat><d:prop>%s%s<d:getetag>%s</d:getetag></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`,escaped(r.URL.EscapedPath()),length,resource,escaped(etag))
 case "MKCOL": if m.folders[key] { w.WriteHeader(405); return }; m.folders[key]=true; m.mkcols++; w.WriteHeader(201)
 case http.MethodPut:
  m.puts++
  if r.Header.Get("If-None-Match")!="*" { m.t.Error("PUT 未设置禁止覆盖条件") }
  if m.racePut { m.objects[key]=mockObject{data:[]byte("original"),etag:`"original"`}; m.racePut=false; exists=true }
  if exists { w.WriteHeader(412); return }
  obj:=mockObject{data:body,etag:`"dav-`+testSHA(body)+`"`}; m.objects[key]=obj
  if m.losePut { m.losePut=false; loseResponse(w); return }
  if !m.noETag { w.Header().Set("ETag",obj.etag) }; w.WriteHeader(201)
 case "MOVE":
  m.moves++; if !m.move { w.WriteHeader(405); return }
  if r.Header.Get("Overwrite")!="F" { m.t.Error("MOVE 允许了覆盖") }
  dest,e:=url.Parse(r.Header.Get("Destination")); if e!=nil || dest.Host!=r.Host { m.t.Error("MOVE 目标异常"); w.WriteHeader(400); return }
  if m.raceMove { m.objects[dest.Path]=mockObject{data:[]byte("original"),etag:`"original"`};m.raceMove=false }
  if _,ok:=m.objects[dest.Path];ok { w.WriteHeader(412); return }
  if !exists { w.WriteHeader(404); return }; m.objects[dest.Path]=o; delete(m.objects,key)
  if m.loseMove { m.loseMove=false; loseResponse(w); return }; w.WriteHeader(201)
 case http.MethodGet:
  if !exists { w.WriteHeader(404); return }; data:=o.data; if m.corruptGet { data=bytes.Repeat([]byte("!"),len(data)) }; w.Header().Set("Content-Length",strconv.Itoa(len(data))); _,_=w.Write(data)
 case http.MethodDelete: if !exists { w.WriteHeader(404); return };delete(m.objects,key);w.WriteHeader(204)
 default:w.WriteHeader(405)
 }
}

func TestWebDAVStreamMoveAndLostFinalResponse(t *testing.T) {
 for _,readback:=range []bool{false,true} { t.Run(fmt.Sprint(readback),func(t *testing.T){
  m:=newMockDAV(t,true); c:=m.client(t,readback); ctx:=context.Background(); m.loseMove=true
  s,e:=c.Begin(ctx,"nested/中文 +%.bin",11); must(t,e)
  must(t,c.WritePart(ctx,&s,1,0,[]byte("hello "))); must(t,c.WritePart(ctx,&s,2,6,[]byte("world")))
  if _,e=c.Finalize(ctx,&s,testSHA([]byte("hello world")));e==nil { t.Fatal("应丢失 MOVE 响应") }
  s=roundtripState(t,s); restarted:=m.client(t,readback)
  in,e:=restarted.Inspect(ctx,s); must(t,e); if !in.Completed { t.Fatal("无法识别已完成 MOVE") }
  r,e:=restarted.Finalize(ctx,&s,testSHA([]byte("hello world"))); must(t,e)
  if readback && r.ChecksumKind!="sha256" || !readback && r.ChecksumKind!="size" { t.Fatal("回执校验类型失真") }
  m.mu.Lock(); defer m.mu.Unlock()
  if m.puts!=1 || m.moves!=1 || m.mkcols!=1 { t.Fatalf("重复写入或遗漏目录创建: %d %d %d",m.puts,m.moves,m.mkcols) }
  if string(m.objects["/dav/"+s.ObjectKey].data)!="hello world" { t.Fatal("远端内容不正确") }
 }) }
}

func TestWebDAVNoMoveAndVerification(t *testing.T) {
 for _,mode:=range []string{"head","propfind","missing_length","missing_etag","weak_etag","readback","corrupt_readback"} { t.Run(mode,func(t *testing.T){
  m:=newMockDAV(t,false)
  switch mode { case "propfind":m.noHead=true;case "missing_length":m.noLength=true;m.noHead=true;case "missing_etag":m.noETag=true;case "weak_etag":m.weakETag=true;case "readback":m.noETag=true;case "corrupt_readback":m.corruptGet=true }
  readback:=mode=="readback" || mode=="corrupt_readback"; c:=m.client(t,readback);ctx:=context.Background()
  s,e:=c.Begin(ctx,"file",4);must(t,e)
  if s.UploadMode!="stream_put" || s.TempKey!="" { t.Fatal("无 MOVE 应明确采用直接 PUT") }
  e=c.WritePart(ctx,&s,1,0,[]byte("data"))
  if mode=="missing_length" || mode=="corrupt_readback" { if !errors.Is(e,ErrVerification) { t.Fatalf("应拒绝未核验数据: %v",e) }; return }
  must(t,e)
  _,e=c.Finalize(ctx,&s,testSHA([]byte("data")))
  if mode=="missing_etag" || mode=="weak_etag" { if !errors.Is(e,ErrVerification) { t.Fatalf("不能凭大小推断会话身份: %v",e) }; return }
  must(t,e)
  must(t,c.Abort(ctx,s))
  m.mu.Lock(); defer m.mu.Unlock(); if m.moves!=0 || string(m.objects["/dav/file"].data)!="data" { t.Fatal("直接 PUT 错误地执行 MOVE 或删除最终对象") }
 }) }
}

func TestWebDAVLostPutAndTemporaryRecovery(t *testing.T) {
 for _,move:=range []bool{false,true} { t.Run(fmt.Sprint(move),func(t *testing.T){
  m:=newMockDAV(t,move);m.losePut=true;c:=m.client(t,true);ctx:=context.Background()
  s,e:=c.Begin(ctx,"file",4);must(t,e)
  if c.WritePart(ctx,&s,1,0,[]byte("data"))==nil { t.Fatal("应丢失 PUT 响应") }
  s=roundtripState(t,s); c=m.client(t,true)
  in,e:=c.Inspect(ctx,s);must(t,e)
  if move { if in.Completed || len(in.Parts)!=1 { t.Fatal("应识别待发布的临时对象") } } else if !in.Completed { t.Fatal("应识别已经完成的直接 PUT") }
  _,e=c.Finalize(ctx,&s,testSHA([]byte("data")));must(t,e)
  m.mu.Lock();defer m.mu.Unlock();if m.puts!=1 { t.Fatal("恢复时重复上传") }
 }) }
}

func TestWebDAVConflicts(t *testing.T) {
 for _,mode:=range []string{"existing","put_race","move_race","changed_after_put"} { t.Run(mode,func(t *testing.T){
  m:=newMockDAV(t,mode!="put_race");c:=m.client(t,false);ctx:=context.Background()
  if mode=="existing" { m.objects["/dav/file"]=mockObject{data:[]byte("original")}; _,e:=c.Begin(ctx,"file",4);if !errors.Is(e,ErrConflict) { t.Fatal(e) };return }
  s,e:=c.Begin(ctx,"file",4);must(t,e)
  if mode=="put_race" { m.racePut=true; if e=c.WritePart(ctx,&s,1,0,[]byte("data"));!errors.Is(e,ErrConflict) { t.Fatal(e) } } else {
   must(t,c.WritePart(ctx,&s,1,0,[]byte("data")))
   m.mu.Lock();if mode=="move_race" { m.raceMove=true } else { m.objects["/dav/file"]=mockObject{data:[]byte("evil"),etag:`"other"`} };m.mu.Unlock()
   if _,e=c.Finalize(ctx,&s,testSHA([]byte("data")));e==nil { t.Fatal("应拒绝冲突对象") }
  }
  m.mu.Lock();defer m.mu.Unlock();want:="original";if mode=="changed_after_put" { want="evil" };if string(m.objects["/dav/file"].data)!=want { t.Fatal("覆盖了既有对象") }
 }) }
}

func TestWebDAVInterruptedStreamAndAbort(t *testing.T) {
 m:=newMockDAV(t,true);c:=m.client(t,false);ctx:=context.Background()
 s,e:=c.Begin(ctx,"file",8);must(t,e)
 must(t,c.WritePart(ctx,&s,1,0,[]byte("part")))
 restarted:=m.client(t,false)
 if e=restarted.WritePart(ctx,&s,2,4,[]byte("tail"));!errors.Is(e,ErrRestartRequired) { t.Fatal(e) }
 must(t,c.Abort(ctx,s))
 in,e:=restarted.Inspect(ctx,s);must(t,e);if !in.RestartRequired { t.Fatal("中断流必须报告需要重传") }
 s,e=c.Begin(ctx,"complete-temp",4);must(t,e);must(t,c.WritePart(ctx,&s,1,0,[]byte("data")));must(t,c.Abort(ctx,s));must(t,c.Abort(ctx,s))
 m.mu.Lock();defer m.mu.Unlock();if len(m.objects)!=0 { t.Fatal("临时对象未清理") }
}

func TestZeroLengthUploads(t *testing.T) {
 ctx:=context.Background()
 sm:=newMockS3(t);sc:=sm.client(t,false);dm:=newMockDAV(t,true);dc:=dm.client(t,true)
 for name,a:=range map[string]Adapter{"s3":sc,"webdav":dc} { t.Run(name,func(t *testing.T){s,e:=a.Begin(ctx,"empty",0);must(t,e);must(t,a.WritePart(ctx,&s,1,0,nil));r,e:=a.Finalize(ctx,&s,testSHA(nil));must(t,e);if r.Size!=0 { t.Fatal("空对象大小错误") }}) }
}

func TestRedirectNeverLeaksAuthorization(t *testing.T) {
 for _,kind:=range []string{"s3","webdav"} { for _,code:=range []int{301,302,303,307,308} { t.Run(fmt.Sprintf("%s/%d",kind,code),func(t *testing.T){
  var visits atomic.Int64
  sink:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){visits.Add(1);if r.Header.Get("Authorization")!="" { t.Error("跨源泄漏 Authorization") }}));defer sink.Close()
  source:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){w.Header().Set("Location",sink.URL+"/capture");w.WriteHeader(code)}));defer source.Close()
  unsafeClient:=&http.Client{CheckRedirect:func(*http.Request,[]*http.Request)error{return nil},Timeout:time.Second}
  var a Adapter
  if kind=="s3" { c,e:=NewS3Client(S3Config{Endpoint:source.URL,Bucket:"bucket",AccessKey:"key",SecretKey:"secret",PathStyle:true,AllowInsecureLocalTest:true,HTTPClient:unsafeClient});must(t,e);a=c } else { c,e:=NewWebDAVClient(WebDAVConfig{Endpoint:source.URL,Username:"name",Password:"secret",AllowInsecureLocalTest:true,HTTPClient:unsafeClient});must(t,e);a=c }
  if _,e:=a.Probe(context.Background());e==nil { t.Fatal("重定向应被拒绝") }
  if visits.Load()!=0 { t.Fatal("请求到达了未授权的源") }
 }) } }
}

func TestSignatureCanonicalEncodingAndDefaultRegion(t *testing.T) {
 c,e:=NewS3Client(S3Config{Endpoint:"https://storage.example.test",Bucket:"bucket",AccessKey:"test-access",SecretKey:"test-secret",PathStyle:true});must(t,e)
 if c.region!="us-east-1" { t.Fatal("默认区域错误") }
 u:=c.objectURL("目录/a +%:@!()*.txt",url.Values{"uploadId":{"space +/?&"},"partNumber":{"2"}})
 req,e:=http.NewRequest(http.MethodPut,u.String(),strings.NewReader("data"));must(t,e)
 req.Header.Set("Content-Type","application/octet-stream")
 c.sign(req,testSHA([]byte("data")),time.Date(2026,12,25,1,2,3,0,time.UTC))
 must(t,verifySignature(req,[]byte("data"),"us-east-1","test-secret"))
 if !strings.Contains(req.URL.EscapedPath(),"%2B%25%3A%40%21%28%29%2A") { t.Fatalf("URI 未规范编码: %s",req.URL.EscapedPath()) }
}
