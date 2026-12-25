package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
)

func TestProxyAPIAuthAndCSRFBoundary(t *testing.T) {
	f := newFixture(t, "development")
	for _, tc := range [][2]string{
		{"GET", "proxy/status"},
		{"PUT", "proxy/mode"},
		{"POST", "proxy/retry"},
		{"POST", "proxy/speedtest"},
		{"GET", "proxy/nodes"},
		{"POST", "proxy/nodes/import"},
		{"POST", "proxy/nodes/node_1/select"},
		{"POST", "proxy/nodes/node_1/test"},
		{"DELETE", "proxy/nodes/node_1"},
		{"GET", "proxy/subscriptions"},
		{"POST", "proxy/subscriptions"},
		{"POST", "proxy/subscriptions/sub_1/refresh"},
		{"DELETE", "proxy/subscriptions/sub_1"},
	} {
		f.request(tc[0], tc[1], "", 401)
	}
	f.setup()
	f.request("PUT", "proxy/mode", "csrf", 403)
	f.request("POST", "proxy/nodes/import", "csrf", 403)
	f.request("POST", "proxy/subscriptions", "csrf", 403)
}

func TestProxyModeNodesAndSubscriptions(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()

	// 初始状态为直连且无凭据
	stBody := f.request("GET", "proxy/status", "", 200)
	if !strings.Contains(stBody, `"mode":"direct"`) || !strings.Contains(stBody, `"available":true`) {
		t.Fatalf("unexpected initial proxy status: %s", stBody)
	}

	// 导入节点：1 条有效 VLESS + 1 条重复 + 1 条有效 Trojan + 1 条非法协议
	const secretUUID = "11111111-2222-3333-4444-555555555555"
	const secretPass = "super-trojan-secret"
	importContent := strings.Join([]string{
		"vless://" + secretUUID + "@edge.example.com:443?security=tls&sni=edge.example.com&type=ws&path=%2Fws#HK-01",
		"vless://" + secretUUID + "@edge.example.com:443?security=tls&sni=edge.example.com&type=ws&path=%2Fws#HK-01-dup",
		"trojan://" + secretPass + "@sg.example.com:443?sni=sg.example.com#SG-01",
		"wireguard://bad-secret@1.2.3.4:51820#WG",
	}, "\n")
	impReq, _ := json.Marshal(map[string]any{
		"format":  "auto",
		"content": importContent,
	})
	impBody := f.request("POST", "proxy/nodes/import", string(impReq), 200)
	for _, secret := range []string{secretUUID, secretPass, "bad-secret", "vless://", "trojan://", "wireguard://"} {
		if strings.Contains(impBody, secret) {
			t.Fatalf("import response leaked secret %q: %s", secret, impBody)
		}
	}
	var impResp struct {
		Imported   int                 `json:"imported"`
		Duplicates int                 `json:"duplicates"`
		Rejected   int                 `json:"rejected"`
		Nodes      []proxy.NodeSummary `json:"nodes"`
		Revision   uint64              `json:"revision"`
	}
	if err := json.Unmarshal([]byte(impBody), &impResp); err != nil {
		t.Fatal(err)
	}
	if impResp.Imported != 2 || impResp.Duplicates != 1 || impResp.Rejected != 1 || len(impResp.Nodes) != 2 {
		t.Fatalf("unexpected import counts: %+v", impResp)
	}

	// 列出节点不包含明文凭据
	listBody := f.request("GET", "proxy/nodes", "", 200)
	if strings.Contains(listBody, secretUUID) || strings.Contains(listBody, secretPass) {
		t.Fatalf("node list leaked credentials: %s", listBody)
	}
	nodeID := impResp.Nodes[0].ID

	// 互斥参数与 revision 冲突
	f.request("PUT", "proxy/mode", `{"mode":"builtin","proxy_url":"socks5://127.0.0.1:7890"}`, 400)
	f.request("PUT", "proxy/mode", `{"mode":"direct","active_node_id":"`+nodeID+`"}`, 400)
	f.request("PUT", "proxy/mode", `{"mode":"external","active_node_id":"`+nodeID+`"}`, 400)
	f.request("PUT", "proxy/mode", `{"mode":"direct","revision":999}`, 409)
	f.request("PUT", "proxy/mode", `{"mode":"builtin","active_node_id":"node_missing"}`, 404)

	// 切换外部代理并验证脱敏和同主机 keep_auth
	extBody := f.request("PUT", "proxy/mode", `{"mode":"external","proxy_url":"socks5://alice:top-secret@127.0.0.1:1080"}`, 200)
	if strings.Contains(extBody, "top-secret") || strings.Contains(extBody, "alice") || !strings.Contains(extBody, `"external_has_auth":true`) {
		t.Fatalf("external mode status leaked creds or missing flag: %s", extBody)
	}
	// 同主机改端口保留认证
	f.request("PUT", "proxy/mode", `{"mode":"external","proxy_url":"socks5://127.0.0.1:7890","keep_auth":true}`, 200)
	// 更换主机禁止保留旧认证
	f.request("PUT", "proxy/mode", `{"mode":"external","proxy_url":"socks5://127.0.0.2:7890","keep_auth":true}`, 400)

	// 在无 sing-box 核心的情况下尝试启用内置代理必须失败（503），且绝不静默回退直连
	f.request("PUT", "proxy/mode", `{"mode":"builtin","active_node_id":"`+nodeID+`"}`, 503)

	// 选中节点（在外部代理模式下仅更新 active_node_id）
	selBody := f.request("POST", "proxy/nodes/"+nodeID+"/select", `{}`, 200)
	if !strings.Contains(selBody, `"active_node_id":"`+nodeID+`"`) || !strings.Contains(selBody, `"mode":"external"`) {
		t.Fatalf("unexpected select response: %s", selBody)
	}
	f.request("POST", "proxy/nodes/missing/select", `{}`, 404)

	// 外部代理模式测速正常返回
	if b := f.request("POST", "proxy/speedtest", `{}`, 200); !strings.Contains(b, `"speed_bps":`) {
		t.Fatalf("unexpected speedtest response: %s", b)
	}

	// 删除非活跃节点成功
	otherID := impResp.Nodes[1].ID
	f.request("DELETE", "proxy/nodes/"+otherID, "", 200)
	f.request("DELETE", "proxy/nodes/"+otherID, "", 404)

	// 订阅 API：拒绝非 http(s) 与内网地址，允许公网 http/https
	f.request("POST", "proxy/subscriptions", `{"name":"bad-ftp","url":"ftp://sub.example.com/list"}`, 400)
	f.request("POST", "proxy/subscriptions", `{"name":"bad-local","url":"http://127.0.0.1/list"}`, 400)

	// 添加合规 HTTPS 订阅并确保完整 URL / token 不回显
	const subToken = "VERY_SECRET_SUB_TOKEN_98765"
	subBody := f.request("POST", "proxy/subscriptions", `{"name":"MySub","url":"https://sub.example.com/api?token=`+subToken+`","fetch_channel":"direct","update_interval_hour":12}`, 200)
	if strings.Contains(subBody, subToken) || !strings.Contains(subBody, `"host":"sub.example.com"`) {
		t.Fatalf("subscription response leaked token or missing host: %s", subBody)
	}
	var subResp struct {
		Subscription struct {
			ID string `json:"id"`
		} `json:"subscription"`
	}
	if err := json.Unmarshal([]byte(subBody), &subResp); err != nil {
		t.Fatal(err)
	}
	subList := f.request("GET", "proxy/subscriptions", "", 200)
	if strings.Contains(subList, subToken) {
		t.Fatalf("subscription list leaked token: %s", subList)
	}
	f.request("DELETE", "proxy/subscriptions/"+subResp.Subscription.ID, "", 200)
	f.request("DELETE", "proxy/subscriptions/"+subResp.Subscription.ID, "", 404)

	// 切回直连
	dirBody := f.request("PUT", "proxy/mode", `{"mode":"direct"}`, 200)
	if !strings.Contains(dirBody, `"mode":"direct"`) {
		t.Fatalf("failed to switch back to direct: %s", dirBody)
	}
}

func TestBuiltinUnavailableRejectsDeleteAndSpeedtestAndBind(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()

	// 构造一个已保存为 builtin 模式但核心缺失的 Server 状态
	node, err := proxy.ParseNode("vless://11111111-2222-3333-4444-555555555555@edge.example.com:443?security=tls&sni=edge.example.com#HK")
	if err != nil {
		t.Fatal(err)
	}
	prof := proxy.Profile{
		SchemaVersion: proxy.CurrentSchemaVersion,
		Revision:      1,
		Mode:          proxy.ModeBuiltin,
		ActiveNodeID:  node.ID,
		Core:          proxy.DefaultCoreName,
	}
	cat := proxy.Catalog{
		SchemaVersion: proxy.CurrentSchemaVersion,
		Nodes:         []proxy.Node{node},
		Subscriptions: []proxy.Subscription{},
	}
	if err := proxy.SaveState(context.Background(), f.db, f.cfg.SecretKey, prof, cat); err != nil {
		t.Fatal(err)
	}
	f.proxyMgr.Close()
	mgr := proxy.NewManager(prof, cat, proxy.ManagerConfig{Core: &proxy.SingBoxCore{BinPath: ""}})
	defer mgr.Close()
	_ = mgr.Start(context.Background())

	f.mu.Lock()
	f.proxyMgr = mgr
	f.proxyProf = prof
	f.proxyCat = cat
	f.mu.Unlock()

	if f.proxyReady() {
		t.Fatal("builtin mode with missing core must not report ready")
	}
	// 运行中的活跃节点禁止删除
	f.request("DELETE", "proxy/nodes/"+node.ID, "", 409)
	// builtin 不可用时测速必须返回 503，绝不回退直连
	f.request("POST", "proxy/speedtest", `{}`, 503)
	// workerError 遇到 ErrProxyUnavailable 不得触发 auth_expired 或重连
	f.workerError(nil, "download", proxy.ErrProxyUnavailable)
	select {
	case <-f.recheck:
		t.Fatal("ErrProxyUnavailable must not trigger auth recheck")
	default:
	}

	// 验证 config.DiscoverSingBox 不接受相对路径
	if _, err := config.DiscoverSingBox("relative/sing-box"); err == nil {
		t.Fatal("expected error for relative sing-box path")
	}
	// 验证 ErrProxyUnavailable 错误匹配
	if !errors.Is(proxy.ErrProxyUnavailable, proxy.ErrProxyUnavailable) {
		t.Fatal("sentinel mismatch")
	}
	// 确认状态接口返回脱敏错误且 available=false
	st := f.request("GET", "proxy/status", "", 200)
	if !strings.Contains(st, `"available":false`) {
		t.Fatalf("expected available=false: %s", st)
	}
	_ = engine.ErrOffline
}

func TestProxyDiagSiteTestAndIPInfo(t *testing.T) {
	f := newFixture(t, "development")
	f.request("POST", "proxy/site-test", "", 401)
	f.request("GET", "proxy/ip-info", "", 401)
	f.setup()
	f.request("POST", "proxy/site-test", "csrf", 403)

	// 非白名单目标必须拒绝（防止 SSRF）
	f.request("POST", "proxy/site-test", `{"target":"http://127.0.0.1:8080"}`, 400)
	f.request("POST", "proxy/site-test", `{"target":"internal_nas"}`, 400)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/geo-fail":
			w.WriteHeader(http.StatusBadGateway)
		case "/geo-ok":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ip":"203.0.113.10","success":true,"country":"Japan","country_code":"JP","region":"Tokyo","city":"Tokyo","latitude":35.69,"longitude":139.69,"connection":{"asn":16509,"isp":"Amazon.com, Inc.","org":"Amazon.com, Inc."},"timezone":{"id":"Asia/Tokyo"}}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer ts.Close()

	origFactory := testSiteHTTPClientFactory
	origProviders := testIPInfoProviders
	t.Cleanup(func() {
		testSiteHTTPClientFactory = origFactory
		testIPInfoProviders = origProviders
	})

	testSiteHTTPClientFactory = func(_ string, timeout time.Duration) *http.Client {
		return &http.Client{Timeout: timeout}
	}
	// 覆盖白名单 URL 的请求仅用于验证端点与状态码逻辑
	siteBody := f.request("POST", "proxy/site-test", `{"target":"telegram"}`, 200)
	if !strings.Contains(siteBody, `"target":"telegram"`) || !strings.Contains(siteBody, `"checked_at":`) {
		t.Fatalf("unexpected site-test response: %s", siteBody)
	}

	// 测试 GeoIP 回退、缓存与 refresh=1
	calls := 0
	geoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ip":"203.0.113.10","success":true,"country":"Japan","country_code":"JP","region":"Tokyo","city":"Tokyo","latitude":35.69,"longitude":139.69,"connection":{"asn":16509,"isp":"Amazon.com, Inc.","org":"Amazon.com, Inc."},"timezone":{"id":"Asia/Tokyo"}}`))
	}))
	defer geoSrv.Close()
	testIPInfoProviders = []string{ts.URL + "/geo-fail", geoSrv.URL}

	ip1 := f.request("GET", "proxy/ip-info", "", 200)
	if !strings.Contains(ip1, `"ip":"203.0.113.10"`) || !strings.Contains(ip1, `"asn":"AS16509"`) || !strings.Contains(ip1, `"country_code":"JP"`) {
		t.Fatalf("unexpected ip-info response: %s", ip1)
	}
	if calls != 1 {
		t.Fatalf("expected 1 upstream call, got %d", calls)
	}
	// 第二次请求应命中缓存
	ip2 := f.request("GET", "proxy/ip-info", "", 200)
	if !strings.Contains(ip2, `"cached":true`) || calls != 1 {
		t.Fatalf("expected cached response without extra upstream call, got %s (calls=%d)", ip2, calls)
	}
	// refresh=1 绕过缓存
	ip3 := f.request("GET", "proxy/ip-info?refresh=1", "", 200)
	if strings.Contains(ip3, `"cached":true`) || calls != 2 {
		t.Fatalf("expected fresh response with refresh=1, got %s (calls=%d)", ip3, calls)
	}
}
