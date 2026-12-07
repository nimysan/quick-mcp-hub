package webui

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/nimysan/mcp-hub/internal/config"
)

// 配置页的一次性口令。
//
// 为什么还要它：环回 Host 那道闸已经挡住了经 DNS rebinding 过来的网页（见
// guard）。口令是第二层——它不依赖浏览器正确上报 Host，也不依赖我们把每个
// 新端点都记得挂上闸。一层出纰漏时另一层还在。
//
// 口令每次启动重新生成，所以旧窗口在程序重启后自然失效。
//
// 它为什么可以落盘：口令能做的事，等于「操作本机这个配置页」。同机同用户的
// 进程本来就能直接读系统钥匙串，不需要绕这个页面——所以落一个 0600 的文件
// 不会给同机攻击者新增能力。它要防的是**浏览器里的网页**，而网页读不到本地
// 文件。这也是本地服务（Jupyter 那类）惯用的做法。
//
// 落盘是必需的：第二次双击程序时，新进程探测到已有实例后要打开那个页面，
// 而口令在旧进程的内存里。没有这个文件，新进程只能打开一个用不了的页面。

// tokenHeader 是页面发请求时带口令的头。
const tokenHeader = "X-MCPHub-Token"

// tokenQuery 是地址栏里带口令的参数名。
//
// 为什么还要一条 query 的路：托盘菜单的「查看日志」是用**顶层导航**打开
// /api/log 的（见 main.go），浏览器导航带不了自定义头。
const tokenQuery = "t"

// newToken 生成一个新口令。
func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("生成配置页口令失败: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// tokenPath 返回口令文件路径，和 channels.json 同一个目录。
func tokenPath() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, config.Namespace, "ui-token"), nil
}

// writeToken 把口令写进那个文件，只有当前用户可读。
//
// 走「同目录临时文件 + rename」：直接截断写的话，另一个进程可能读到半截。
func writeToken(tok string) error {
	p, err := tokenPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".ui-token-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(tok); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// ReadToken 读出当前在跑的那个实例的口令。
//
// 第二次双击程序时，新进程用它拼出一个可用的页面地址。读不到就返回空串，
// 调用方照常打开页面——那样页面会提示用户从托盘菜单重新打开，比什么都不
// 做要好。
func ReadToken() string {
	p, err := tokenPath()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// RemoveToken 删掉口令文件。退出时做，失败不算错。
//
// 留着也不算漏洞（下次启动会覆盖，而旧口令对应的进程已经没了），删掉只是
// 不留无用的文件。
func RemoveToken() {
	if p, err := tokenPath(); err == nil {
		_ = os.Remove(p)
	}
}

// WithToken 给页面地址带上口令。
func WithToken(pageURL, tok string) string {
	if tok == "" {
		return pageURL
	}
	sep := "?"
	if strings.Contains(pageURL, "?") {
		sep = "&"
	}
	return pageURL + sep + tokenQuery + "=" + tok
}

// checkToken 校验这次请求带的口令。
//
// 头和 query 都认：页面自己的 fetch 走头，顶层导航（看日志）走 query。
// 比较用 subtle.ConstantTimeCompare，不给计时侧信道留口子。
func (s *Server) checkToken(r *http.Request) bool {
	if s.token == "" {
		// 没有口令可比时一律拒绝，而不是放过。否则生成口令失败会把这道闸
		// 静默打开，成为最糟的那种失效方式。
		return false
	}
	got := r.Header.Get(tokenHeader)
	if got == "" {
		got = r.URL.Query().Get(tokenQuery)
	}
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1
}

// needToken 是第三道闸，挂在 /api 端点上。
//
// 页面本身（/）刻意不挂：首次打开时地址栏带着口令，而页面随后会把它收进
// sessionStorage 并把地址栏清干净（那 3 个外链不该把口令带进 Referer）。
// 清掉之后刷新页面就没有口令可交了，所以 / 只过前两道闸。口令从不出现在
// 任何响应体里，所以网页即使读到 / 的 HTML 也拿不到它。
//
// /healthz 也不挂：单实例探测由另一个进程发起，它在读到口令文件之前还不
// 知道口令。那个端点只回版本号。
func (s *Server) needToken(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.checkToken(r) {
			writeErr(w, http.StatusForbidden, fmt.Errorf("缺少或错误的配置页口令，请从托盘菜单重新打开配置页"))
			return
		}
		h(w, r)
	}
}
