package httpapi

// A06:控制台安全渲染 —— 外部文本走 DOM 文本节点,不用 innerHTML 拼接;
// 统一请求入口带会话内存令牌,支持清除与 401 提示。

import (
	"strings"
	"testing"

	"akira-reference/internal/app"
)

func TestDashboardUsesSafeDOMRendering(t *testing.T) {
	html := app.DashboardHTML()
	// 不再用 innerHTML 拼接外部数据
	if strings.Contains(html, ".innerHTML=") && strings.Contains(html, "i.title") {
		t.Fatal("external title must not be written via innerHTML")
	}
	for _, required := range []string{"createTextNode", "textContent", "addEventListener", "apiFetch", "Authorization"} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard HTML missing %q", required)
		}
	}
}

func TestDashboardHasSessionTokenControls(t *testing.T) {
	html := app.DashboardHTML()
	for _, required := range []string{"auth-token", "清除", "401"} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard HTML missing token control %q", required)
		}
	}
}

func TestDashboardHasFilterControls(t *testing.T) {
	// C08 迭代:前端筛选控件接 API 的 status/severity/rule_id
	html := app.DashboardHTML()
	for _, required := range []string{"f-status", "f-severity", "f-rule", "rule_id", "severity", "status="} {
		if !strings.Contains(html, required) {
			t.Fatalf("dashboard HTML missing filter control %q", required)
		}
	}
}
