package webui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// 这一组锁住第三道闸：配置页口令。前两道（环回 Host、同站）见 security_test.go。
//
// 靶子大多用 /api/log：LogPath 为空时它回 404，不碰 Manager。403 和 404 的
// 区别因此干净地只反映闸的判断，而不是 handler 的行为。

// sameSiteReq 造一个「我们自己页面的 fetch」那样的请求，但不带口令。
func sameSiteReq(method, path string) *http.Request {
	r := httptest.NewRequest(method, "http://127.0.0.1:7801"+path, nil)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Origin", "http://127.0.0.1:7801")
	return r
}

// TestAPIEndpointsNeedToken 每个 /api 端点不带口令都该被拒。
//
// 逐个列而不是抽查：漏网的端点就是漏洞，而漏网往往是「加了新端点但忘了
// 挂闸」造成的。
func TestAPIEndpointsNeedToken(t *testing.T) {
	s := New(nil, "test")
	paths := []string{
		"/api/descriptors", "/api/channels", "/api/channels/test",
		"/api/channels/check", "/api/mail/guess", "/api/channels/delete",
		"/api/log", "/api/oauth/start", "/api/oauth/status",
		"/api/oauth/cancel", "/api/oauth/complete",
		"/api/napcat/detect", "/api/napcat/configure", "/api/napcat/start",
		"/api/feishu-web/job", "/api/feishu-web/status",
		"/api/feishu-web/pair", "/api/feishu-web/extract",
	}
	for _, p := range paths {
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, sameSiteReq(http.MethodPost, p))
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s 不带口令时状态 %d，应当 403", p, rec.Code)
		}
	}
}

// TestTokenInHeaderPasses 页面自己的 fetch 走请求头这条路。
func TestTokenInHeaderPasses(t *testing.T) {
	s := New(nil, "test")
	r := sameSiteReq(http.MethodGet, "/api/log")
	r.Header.Set(tokenHeader, s.token)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, r)
	if rec.Code == http.StatusForbidden {
		t.Fatalf("带了正确口令还是 403: %s", rec.Body.String())
	}
	if rec.Code != http.StatusNotFound {
		t.Errorf("状态 %d，LogPath 为空时应当 404", rec.Code)
	}
}

// TestTokenInQueryPasses 托盘的「查看日志」是顶层导航，带不了自定义头，
// 所以 query 这条路必须留着。
func TestTokenInQueryPasses(t *testing.T) {
	s := New(nil, "test")
	r := httptest.NewRequest(http.MethodGet,
		"http://127.0.0.1:7801/api/log?"+tokenQuery+"="+s.token, nil)
	// 顶层导航的形状：Sec-Fetch-Site 是 none，没有 Origin。
	r.Header.Set("Sec-Fetch-Site", "none")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, r)
	if rec.Code == http.StatusForbidden {
		t.Fatalf("query 带口令还是 403: %s", rec.Body.String())
	}
}

// TestWrongTokenRejected 口令不对和没有口令一样拒。
func TestWrongTokenRejected(t *testing.T) {
	s := New(nil, "test")
	for _, bad := range []string{"x", "", strings.Repeat("a", 43)} {
		r := sameSiteReq(http.MethodGet, "/api/log")
		r.Header.Set(tokenHeader, bad)
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, r)
		if rec.Code != http.StatusForbidden {
			t.Errorf("口令 %q 竟然放过了，状态 %d", bad, rec.Code)
		}
	}
}

// TestOpenEndpointsNeedNoToken 页面本身、图标、探测端点不要口令。
//
// 页面不要是设计的一部分：首次打开时口令在地址栏，页面随后把它收进
// sessionStorage 并清掉地址栏；清掉之后刷新就没有口令可交了。
// 探测端点不要，是因为发起探测的那个进程此刻还不知道口令。
func TestOpenEndpointsNeedNoToken(t *testing.T) {
	s := New(nil, "test")
	for _, p := range []string{"/", "/favicon.ico", "/healthz"} {
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, sameSiteReq(http.MethodGet, p))
		if rec.Code != http.StatusOK {
			t.Errorf("%s 不带口令时状态 %d，应当 200", p, rec.Code)
		}
	}
}

// TestEmptyTokenRejectsEverything 生成口令失败时必须是 fail-closed。
//
// 那种情况下页面用不了，但不会静默少一道闸 —— 后者是更糟的失效方式。
func TestEmptyTokenRejectsEverything(t *testing.T) {
	s := New(nil, "test")
	s.token = "" // 模拟 newToken 失败
	for _, p := range []string{"/api/log", "/api/descriptors"} {
		r := sameSiteReq(http.MethodGet, p)
		// 连空口令一起送上：不能因为「两边都空」就判相等。
		r.Header.Set(tokenHeader, "")
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, r)
		if rec.Code != http.StatusForbidden {
			t.Errorf("口令为空时 %s 状态 %d，应当 403", p, rec.Code)
		}
	}
}

// TestTokenNeverAppearsInResponses 是整个设计依赖的那个不变量。
//
// 页面本身不要口令就能取到，所以如果口令出现在它的响应里，一个能过前两道
// 闸的网页读一次 / 就拿到了口令，这道闸等于不存在。
func TestTokenNeverAppearsInResponses(t *testing.T) {
	s := New(nil, "v1.2.3")
	if s.token == "" {
		t.Fatal("这次没生成出口令，测不了")
	}
	for _, p := range []string{"/", "/healthz", "/favicon.ico"} {
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, sameSiteReq(http.MethodGet, p))
		if strings.Contains(rec.Body.String(), s.token) {
			t.Errorf("%s 的响应里带上了口令", p)
		}
		for k, vs := range rec.Header() {
			for _, v := range vs {
				if strings.Contains(v, s.token) {
					t.Errorf("%s 的响应头 %s 里带上了口令", p, k)
				}
			}
		}
	}
}

// TestTokensDifferPerServer 每次启动都该是新口令，旧窗口因此自然失效。
func TestTokensDifferPerServer(t *testing.T) {
	a, b := New(nil, "test"), New(nil, "test")
	if a.token == "" || b.token == "" {
		t.Fatal("没生成出口令")
	}
	if a.token == b.token {
		t.Error("两次启动拿到了同一个口令")
	}
}

// TestWithToken 拼接要认得地址里已经有 query 的情况 —— /api/log 那条路会用到。
func TestWithToken(t *testing.T) {
	cases := []struct{ in, tok, want string }{
		{"http://127.0.0.1:7801", "abc", "http://127.0.0.1:7801?t=abc"},
		{"http://127.0.0.1:7801/api/log", "abc", "http://127.0.0.1:7801/api/log?t=abc"},
		{"http://127.0.0.1:7801/x?a=1", "abc", "http://127.0.0.1:7801/x?a=1&t=abc"},
		{"http://127.0.0.1:7801", "", "http://127.0.0.1:7801"},
	}
	for _, c := range cases {
		if got := WithToken(c.in, c.tok); got != c.want {
			t.Errorf("WithToken(%q, %q) = %q，想要 %q", c.in, c.tok, got, c.want)
		}
	}
}

// TestTokenFileRoundTrip 口令文件要能被另一个进程读回来 —— 第二次双击那条
// 路全靠它。顺带确认权限是 0600。
func TestTokenFileRoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("AppData", filepath.Join(home, "AppData", "Roaming"))

	if got := ReadToken(); got != "" {
		t.Errorf("还没写就读到了 %q", got)
	}
	tok, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeToken(tok); err != nil {
		t.Fatal(err)
	}
	if got := ReadToken(); got != tok {
		t.Errorf("读回 %q，写进去的是 %q", got, tok)
	}

	// Windows 的权限模型不是 Unix 的那套位，Perm() 在那边不反映真实的 ACL。
	if runtime.GOOS != "windows" {
		p, err := tokenPath()
		if err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if perm := st.Mode().Perm(); perm != 0o600 {
			t.Errorf("口令文件权限 %04o，应当 0600", perm)
		}
	}

	RemoveToken()
	if got := ReadToken(); got != "" {
		t.Errorf("删掉之后还读到 %q", got)
	}
}
