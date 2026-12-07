package webui

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// 这一组是安全回归测试：它们锁住 guard 的两道闸。
//
// 背景：配置页是一个没有登录的本机 HTTP 服务，端点能改渠道配置、写 NapCat
// 的配置文件、启动进程，还能拿钥匙串里的凭据去连一台服务器。只要浏览器里
// 的任意网页能调到它，上面每一件事都能被那个网页做掉。

// allGuardedPaths 覆盖每个注册点，确保新加的端点也被同一道闸挡住。
//
// 这里刻意把路径写全而不是只抽查几个：漏网的端点就是漏洞，而漏网往往是
// 「加了新端点但忘了挂闸」造成的。
func allGuardedPaths() []string {
	return []string{
		"/",
		"/favicon.ico",
		"/healthz",
		"/api/descriptors",
		"/api/channels",
		"/api/channels/test",
		"/api/channels/check",
		"/api/mail/guess",
		"/api/channels/delete",
		"/api/log",
		"/api/oauth/start",
		"/api/oauth/status",
		"/api/oauth/cancel",
		"/api/oauth/complete",
		"/api/napcat/detect",
		"/api/napcat/configure",
		"/api/napcat/start",
		"/api/feishu-web/job",
		"/api/feishu-web/status",
		"/api/feishu-web/pair",
		"/api/feishu-web/extract",
	}
}

// TestGuardRejectsRebindingHost 模拟 DNS rebinding。
//
// 攻击者让自己的域名解析到 127.0.0.1。浏览器以为还在访问 evil.example，
// 于是 Origin 和 Host 都是 evil.example:7801 —— 两边一致，同站闸会放过。
// 把这条路堵死的是 Host 必须是环回地址：浏览器填的 Host 永远是用户访问的
// 那个域名，不可能变成 127.0.0.1。
func TestGuardRejectsRebindingHost(t *testing.T) {
	s := New(nil, "test")
	for _, path := range allGuardedPaths() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "http://evil.example:7801"+path, nil)
		// 重绑定之后这两个头在浏览器看来是「同站」，伪造不出来也不需要伪造。
		req.Header.Set("Origin", "http://evil.example:7801")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		s.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s 在重绑定的 Host 下状态 %d，应当 403", path, rec.Code)
		}
	}
}

// TestGuardRejectsCrossSite 锁住原来那道同站闸：Host 是环回地址，但请求
// 由另一个站点的页面发起。
func TestGuardRejectsCrossSite(t *testing.T) {
	s := New(nil, "test")
	for _, path := range allGuardedPaths() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7801"+path, nil)
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		s.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s 在跨站请求下状态 %d，应当 403", path, rec.Code)
		}
	}
}

// TestGuardAcceptsLoopbackForms 确认三种环回写法都能进来，否则用户在地址栏
// 里敲 localhost 就会被自己的程序拒之门外。
//
// 只用 /healthz 和 /：其余端点要走 Manager，而这里刻意传了 nil。
func TestGuardAcceptsLoopbackForms(t *testing.T) {
	s := New(nil, "test")
	hosts := []string{"127.0.0.1:7801", "localhost:7801", "[::1]:7801"}
	for _, host := range hosts {
		for _, path := range []string{"/", "/healthz"} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "http://"+host+path, nil)
			s.mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("Host=%s 请求 %s 状态 %d，应当 200", host, path, rec.Code)
			}
		}
	}
}

// TestHealthzStaysReachableForSingleInstanceProbe 保住单实例探测这条路。
//
// 第二次双击程序时，新进程会 GET /healthz 判断端口上占着的是不是自己。
// 那是一个非浏览器请求：不带 Origin、不带 Sec-Fetch-Site，Host 是环回地址。
// 两道闸都必须放过它，否则第二次双击会误判成「端口被别的程序占了」。
func TestHealthzStaysReachableForSingleInstanceProbe(t *testing.T) {
	s := New(nil, "v9.9.9")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7801/healthz", nil)
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("探测被挡住了，状态 %d", rec.Code)
	}
}
