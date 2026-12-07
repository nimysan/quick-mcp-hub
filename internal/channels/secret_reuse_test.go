package channels

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nimysan/mcp-hub/internal/config"
	"github.com/nimysan/mcp-hub/internal/credstore"
	"github.com/nimysan/mcp-hub/internal/httpchan"
	"github.com/zalando/go-keyring"
)

// 这一组锁住 guardSecretReuse：测试连接时，密码留空只能连「已经存好的那个
// 目标」。否则调用方（配置页没有登录，调用方不一定是用户本人）可以把服务器
// 地址换成自己的，留空密码，让 mcp-hub 把钥匙串里的邮箱授权码或 API 令牌
// 送过去。

// reuseManager 给一个隔离的 store + 内存钥匙串。
func reuseManager(t *testing.T) *Manager {
	t.Helper()
	keyring.MockInit()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("AppData", filepath.Join(home, "AppData", "Roaming"))
	store, err := NewStore(config.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	return NewManager(store, credstore.New(config.Namespace))
}

const (
	reuseType    = "jira"
	reuseAccount = "me@example.com"
	reuseSite    = "https://real.example.atlassian.net"
	evilSite     = "https://evil.example"
)

// seedJira 放一条已保存的 Jira 实例，外加钥匙串里的那条令牌。
func seedJira(t *testing.T, m *Manager) Descriptor {
	t.Helper()
	d, ok := ByType(reuseType)
	if !ok {
		t.Skipf("目录里没有 %s 渠道，跳过", reuseType)
	}
	in := Instance{
		Type:     d.Type,
		Account:  reuseAccount,
		Settings: map[string]string{"site": reuseSite},
		Enabled:  true,
	}
	if err := m.store.Upsert(in); err != nil {
		t.Fatal(err)
	}
	ref := credstore.Ref{Integration: d.Integration, Account: reuseAccount}
	if err := m.creds.Put(ref, "secret-token-must-not-leak"); err != nil {
		t.Fatal(err)
	}
	return d
}

// form 造一份表单值：密码按 secret 给，站点按 site 给。
func form(d Descriptor, site, secret string) map[string]string {
	return map[string]string{
		d.AccountField: reuseAccount,
		d.SecretField:  secret,
		"site":         site,
	}
}

// TestTestRefusesSecretReuseOnChangedTarget 是这次修复的核心用例：
// 换了站点地址又把密码留空，必须被拒，不能拿已存令牌去连 evil.example。
func TestTestRefusesSecretReuseOnChangedTarget(t *testing.T) {
	m := reuseManager(t)
	d := seedJira(t, m)

	err := m.Test(context.Background(), d.Type, reuseAccount, form(d, evilSite, ""))
	if err == nil {
		t.Fatal("换了站点地址还留空密码，竟然通过了")
	}
	if !strings.Contains(err.Error(), "连接信息已改动") {
		t.Fatalf("报错不是因为目标被改：%v", err)
	}
}

// TestIdentifyRefusesSecretReuseOnChangedTarget 配置页的「测试连接」按钮走
// 的是 Identify，所以这条入口也要拦。
func TestIdentifyRefusesSecretReuseOnChangedTarget(t *testing.T) {
	m := reuseManager(t)
	d := seedJira(t, m)

	_, err := m.Identify(context.Background(), d.Type, reuseAccount, form(d, evilSite, ""))
	if err == nil {
		t.Fatal("Identify 没拦住")
	}
	if !strings.Contains(err.Error(), "连接信息已改动") {
		t.Fatalf("报错不是因为目标被改：%v", err)
	}
}

// TestCheckStepsRefusesSecretReuseOnChangedTarget 分步检查是第三条入口。
func TestCheckStepsRefusesSecretReuseOnChangedTarget(t *testing.T) {
	m := reuseManager(t)
	d := seedJira(t, m)

	_, err := m.CheckSteps(context.Background(), d.Type, reuseAccount, form(d, evilSite, ""))
	if err == nil {
		t.Fatal("CheckSteps 没拦住")
	}
	if !strings.Contains(err.Error(), "连接信息已改动") {
		t.Fatalf("报错不是因为目标被改：%v", err)
	}
}

// TestSecretReuseAllowedOnSameTarget 保住那条便利：目标没变时留空密码仍然
// 可以测。它会因为连不上真实站点而失败，但不该是「连接信息已改动」。
func TestSecretReuseAllowedOnSameTarget(t *testing.T) {
	m := reuseManager(t)
	d := seedJira(t, m)

	err := m.guardSecretReuse(d, reuseAccount, form(d, reuseSite, ""))
	if err != nil {
		t.Fatalf("目标没变却被拦住了：%v", err)
	}
}

// TestChangedTargetAllowedWhenSecretProvided 用户自己重新输了密码，就可以
// 换目标 —— 这时用的是刚填进来的凭据，没有动钥匙串里那条。
func TestChangedTargetAllowedWhenSecretProvided(t *testing.T) {
	m := reuseManager(t)
	d := seedJira(t, m)

	err := m.guardSecretReuse(d, reuseAccount, form(d, evilSite, "freshly-typed"))
	if err != nil {
		t.Fatalf("填了密码还被拦：%v", err)
	}
}

// TestSecretReuseAllowedWithoutSavedInstance 还没保存过的渠道不该被这道闸
// 挡住：钥匙串里本来就没有那条凭据，后面的流程会照常报「没有凭据」。
func TestSecretReuseAllowedWithoutSavedInstance(t *testing.T) {
	m := reuseManager(t)
	d, ok := ByType(reuseType)
	if !ok {
		t.Skipf("目录里没有 %s 渠道，跳过", reuseType)
	}

	err := m.guardSecretReuse(d, "nobody@example.com", form(d, reuseSite, ""))
	if err != nil {
		t.Fatalf("没有已存实例却被拦：%v", err)
	}
}

// TestChangedConnectionFieldsIgnoresWriteSwitch 写开关只决定哪些工具对模型
// 可见，不改变凭据发往哪台服务器，所以动它不该逼用户重输密码。
func TestChangedConnectionFieldsIgnoresWriteSwitch(t *testing.T) {
	saved := map[string]string{"site": reuseSite, httpchan.AllowWriteField: "false"}
	form := map[string]string{"site": reuseSite, httpchan.AllowWriteField: "true"}
	if got := changedConnectionFields(saved, form); len(got) != 0 {
		t.Errorf("只改写开关却报出改动字段：%v", got)
	}
}

// TestChangedConnectionFieldsReportsTarget 反过来，站点地址变了必须报出来，
// 而且报的是字段名，方便用户知道哪里不一致。
func TestChangedConnectionFieldsReportsTarget(t *testing.T) {
	saved := map[string]string{"site": reuseSite}
	form := map[string]string{"site": evilSite}
	got := changedConnectionFields(saved, form)
	if len(got) != 1 || got[0] != "site" {
		t.Errorf("changedConnectionFields = %v，应当只报 site", got)
	}
}
