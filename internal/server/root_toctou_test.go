package server

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// replaceDirWithNewIdentity 将原目录改名移走并在原路径创建同名新目录（真实目录、非链接）。
func replaceDirWithNewIdentity(t *testing.T, dir string, markerContent string) (movedTo string) {
	t.Helper()
	movedTo = dir + ".original"
	if err := os.Rename(dir, movedTo); err != nil {
		t.Fatalf("移动原授权目录失败: %v", err)
	}
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatalf("创建同名替换目录失败: %v", err)
	}
	if markerContent != "" {
		if err := os.WriteFile(filepath.Join(dir, "sentinel.txt"), []byte(markerContent), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return movedTo
}

// 在取根列表之后、打开目录之前替换同名目录：openAllowedDir、probeWritable 与 mkdirAllAllowed 都必须拒绝伪造目录。
func TestOpenAllowedDirRejectsSwapAfterRootsSnapshot(t *testing.T) {
	f := newDesktopFixture(t)
	ctx := context.Background()
	base := t.TempDir()
	dir := filepath.Join(base, "Grant")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	real, err := f.srv.AuthorizeDesktopRoot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	roots := f.srv.allowedRoots()

	replaceDirWithNewIdentity(t, real, "fake-root")
	if h, err := f.srv.openAllowedDir(real, roots); err == nil {
		h.Close()
		t.Fatal("同名替换根目录不应被 openAllowedDir 放行")
	}
	if err := f.srv.probeWritable(real, roots); err == nil {
		t.Fatal("同名替换根目录不应通过写入探测")
	}
	if _, err := f.srv.mkdirAllAllowed(filepath.Join(real, "created-in-fake"), 0755); err == nil {
		t.Fatal("不应在替换后的同名伪造根目录中创建目录")
	}
	if _, err := os.Stat(filepath.Join(real, "created-in-fake")); !os.IsNotExist(err) {
		t.Fatal("伪造目录内出现了服务端创建的子目录")
	}

	// 子目录被替换为指向外部的符号链接后，逐级句柄打开必须拒绝跟随
	dir2 := filepath.Join(base, "Grant2")
	if err := os.MkdirAll(filepath.Join(dir2, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	real2, err := f.srv.AuthorizeDesktopRoot(ctx, dir2)
	if err != nil {
		t.Fatal(err)
	}
	roots2 := f.srv.allowedRoots()
	outside := t.TempDir()
	if err := os.RemoveAll(filepath.Join(real2, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := createTestDirLink(filepath.Join(real2, "sub"), outside); err != nil {
		t.Skipf("无法创建符号链接: %v", err)
	}
	if h, err := f.srv.openAllowedDir(filepath.Join(real2, "sub"), roots2); err == nil {
		h.Close()
		t.Fatal("子目录被替换为符号链接后 openAllowedDir 必须拒绝")
	}
	if _, err := f.srv.mkdirAllAllowed(filepath.Join(real2, "sub", "escape"), 0755); err == nil {
		t.Fatal("不应沿被替换为符号链接的子目录在外部创建目录")
	}
}

func TestBrowseTopLevelDoesNotExposeReplacedRoot(t *testing.T) {
	f := newDesktopFixture(t)
	ticket, err := f.srv.IssueDesktopBootstrapTicket(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := f.client.Get(f.http.URL + "/api/desktop/bootstrap?ticket=" + ticket)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	base := t.TempDir()
	dir := filepath.Join(base, "BrowseGrant")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	real, err := f.srv.AuthorizeDesktopRoot(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	res := browseJSON(t, f, "")
	if !containsBrowsePath(res, real) {
		t.Fatalf("正常浏览顶层应包含已授权目录 %q: %+v", real, res)
	}

	replaceDirWithNewIdentity(t, real, "secret-fake")
	res = browseJSON(t, f, "")
	if containsBrowsePath(res, real) {
		t.Fatalf("目录被同名替换后顶层浏览仍展示了替换目录: %+v", res)
	}
}

func TestMkdirAllAllowedUnderDynamicRoot(t *testing.T) {
	f := newDesktopFixture(t)
	base := t.TempDir()
	dir := filepath.Join(base, "MkGrant")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	real, err := f.srv.AuthorizeDesktopRoot(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(real, "a", "b", "c")
	got, err := f.srv.mkdirAllAllowed(target, 0755)
	if err != nil {
		t.Fatalf("在有效授权根下创建目录失败: %v", err)
	}
	if got != target {
		t.Fatalf("返回路径不一致: %q != %q", got, target)
	}
	for _, p := range []string{"a", "a/b", "a/b/c"} {
		fi, err := os.Stat(filepath.Join(real, p))
		if err != nil || !fi.IsDir() {
			t.Fatalf("目录未创建 %q: %v", p, err)
		}
	}

	outside := filepath.Join(base, "outside", "sub")
	if _, err := f.srv.mkdirAllAllowed(outside, 0755); err == nil {
		t.Fatal("授权范围之外的目录创建必须被拒绝")
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatal("越界目录被实际创建")
	}
}

func TestConcurrentDirectorySwapAndHandleOps(t *testing.T) {
	f := newDesktopFixture(t)
	base := t.TempDir()
	dir := filepath.Join(base, "RaceGrant")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	real, err := f.srv.AuthorizeDesktopRoot(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			moved := real + ".bak"
			if err := os.Rename(real, moved); err == nil {
				_ = os.Mkdir(real, 0755)
				_ = os.RemoveAll(moved)
			}
		}
	}()
	for i := 0; i < 50; i++ {
		roots := f.srv.allowedRoots()
		if h, err := f.srv.openAllowedDir(real, roots); err == nil {
			h.Close()
		}
		_ = f.srv.probeWritable(real, roots)
	}
	close(stop)
	wg.Wait()
}

func TestWave2B2ProbePreviewUsesHandles(t *testing.T) {
	f := newDesktopFixture(t)
	base := t.TempDir()
	dir := filepath.Join(base, "PreviewGrant")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	real, err := f.srv.AuthorizeDesktopRoot(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	cleanWant := filepath.Clean(filepath.Join(real, "not", "yet", "created"))
	got, err := f.srv.wave2b2ProbePreviewDir(cleanWant, f.srv.allowedRoots())
	if err != nil {
		t.Fatalf("预览探测应通过: %v", err)
	}
	if got != cleanWant {
		t.Fatalf("预览路径返回异常: %q 期望 %q", got, cleanWant)
	}
	outside := t.TempDir()
	if err := os.RemoveAll(real); err != nil {
		t.Fatal(err)
	}
	if err := createTestDirLink(real, outside); err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.wave2b2ProbePreviewDir(filepath.Join(real, "a", "b"), f.srv.allowedRoots()); err == nil {
		t.Fatal("授权根被替换为符号链接后预览探测必须失败")
	}
}

func browseJSON(t *testing.T, f *desktopFixture, path string) M {
	t.Helper()
	rel := "fs/browse"
	if path != "" {
		rel += "?path=" + url.QueryEscape(path)
	}
	return f.apiJSON(http.MethodGet, rel, "", http.StatusOK)
}

func containsBrowsePath(res M, want string) bool {
	items, _ := res["items"].([]any)
	for _, it := range items {
		m, _ := it.(M)
		if p, _ := m["path"].(string); strings.EqualFold(p, want) {
			return true
		}
	}
	return false
}

// 严格证明：即使并发外部反复“改名并同名新建真实目录”，openAllowedDir 返回的成功句柄也必须指向原授权身份，绝不指向同名替换目录。
func TestOpenAllowedDirHandleIdentityUnderConcurrentReplacement(t *testing.T) {
	f := newDesktopFixture(t)
	base := t.TempDir()
	dir := filepath.Join(base, "IdentityStorm")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	real, err := f.srv.AuthorizeDesktopRoot(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	roots := f.srv.allowedRoots()
	snap := f.srv.roots.Load()
	var wantIdentity string
	for _, g := range snap.DynamicStates {
		if sameOSPath(g.Path, real) {
			wantIdentity = g.Identity
			break
		}
	}
	if wantIdentity == "" {
		t.Fatal("未找到动态授权身份")
	}

	// 前置验证：正常状态下确实能打开到原授权身份（避免测试因永远失败而假通过）
	{
		h, err := f.srv.openAllowedDir(real, roots)
		if err != nil {
			t.Fatalf("无竞争时应可正常打开授权目录: %v", err)
		}
		id, _ := openHandleIdentity(h)
		h.Close()
		if id != wantIdentity {
			t.Fatalf("初始打开身份不符: %s != %s", id, wantIdentity)
		}
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		moved := real + ".hold"
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := os.Rename(real, moved); err == nil {
				if err := os.Mkdir(real, 0755); err == nil {
					_ = os.WriteFile(filepath.Join(real, "imposter.txt"), []byte("x"), 0600)
					// 保留伪造目录一小段时间供并发打开尝试，随后恢复真实目录
					if err := os.RemoveAll(moved); err == nil {
						continue // 原 inode 被删，此时任何成功打开都必须已失败
					}
				}
				_ = os.Remove(real)
				_ = os.Rename(moved, real)
			}
		}
	}()

	succeeded := 0
	for i := 0; i < 300; i++ {
		time.Sleep(2 * time.Millisecond)
		h, err := f.srv.openAllowedDir(real, roots)
		if err != nil {
			continue
		}
		id, idErr := openHandleIdentity(h)
		h.Close()
		if idErr != nil || id != wantIdentity {
			t.Fatalf("句柄指向了非原授权目录身份: got=%s want=%s err=%v", id, wantIdentity, idErr)
		}
		succeeded++
	}
	close(stop)
	wg.Wait()
	t.Logf("并发替换期间成功打开已验证原身份句柄 %d 次（其余均安全拒绝）", succeeded)
}

// 持有已验证根句柄期间外部重命名并替换同名目录：已打开的句柄继续指向原目录（Linux/macOS 常规语义；Windows 允许删除共享时也如此）。
func TestOpenedHandleRemainsBoundAfterRename(t *testing.T) {
	f := newDesktopFixture(t)
	base := t.TempDir()
	dir := filepath.Join(base, "HeldRoot")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "original.txt"), []byte("orig"), 0600); err != nil {
		t.Fatal(err)
	}
	real, err := f.srv.AuthorizeDesktopRoot(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	roots := f.srv.allowedRoots()
	h, err := f.srv.openAllowedDir(real, roots)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	moved := real + ".renamed"
	if err := os.Rename(real, moved); err != nil {
		t.Skipf("当前环境不允许重命名已打开句柄目录: %v", err)
	}
	if err := os.Mkdir(real, 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(real, "imposter.txt"), []byte("fake"), 0600)

	entries, err := h.ReadDir(-1)
	if err != nil {
		t.Fatal(err)
	}
	seenOrig := false
	for _, e := range entries {
		if e.Name() == "original.txt" {
			seenOrig = true
		}
		if e.Name() == "imposter.txt" {
			t.Fatal("原句柄读取到了替换后的伪造目录内容")
		}
	}
	if !seenOrig {
		t.Fatal("原句柄未读到原目录文件")
	}
	// 在旧句柄上探测写入，文件必须落在已移走的原目录内，而不是伪造目录内
	if err := probeHandle(h, ".handle-probe-check"); err != nil {
		t.Logf("原目录在测试清理或权限下探测返回: %v", err)
	}
	ents2, _ := os.ReadDir(real)
	for _, e := range ents2 {
		if strings.HasPrefix(e.Name(), ".handle-probe-check") || strings.HasPrefix(e.Name(), ".tg-fnos-dl-probe-") {
			t.Fatal("探测文件被写入了伪造替换目录")
		}
	}
}
