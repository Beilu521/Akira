package main

// 迭代 C:--log-format json —— 运维/审计事件以 JSON 输出,机器可读。

import (
	"log/slog"
	"os"
	"strings"
	"testing"
)

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	fn()
	_ = w.Close()
	os.Stderr = old
	var buf strings.Builder
	tmp := make([]byte, 4096)
	for {
		n, rerr := r.Read(tmp)
		buf.Write(tmp[:n])
		if rerr != nil {
			break
		}
	}
	return buf.String()
}

func TestLogFormatJSONAndText(t *testing.T) {
	// json 模式:审计类事件输出为合法 JSON 行(含 action 与 role 键)
	logFormat = "json"
	verboseFlag = false
	jsonOut := captureStderr(t, func() {
		setupLogger()
		slog.Info("audit", "action", "approve", "role", "operator")
	})
	if !strings.Contains(jsonOut, `"action":"approve"`) || !strings.Contains(jsonOut, `"msg":"audit"`) {
		t.Fatalf("json log missing fields: %s", jsonOut)
	}
	// text 模式:同样内容为键值对
	logFormat = "text"
	textOut := captureStderr(t, func() {
		setupLogger()
		slog.Info("audit", "action", "approve", "role", "operator")
	})
	if strings.Contains(textOut, `"msg"`) || !strings.Contains(textOut, "action=approve") {
		t.Fatalf("text log wrong: %s", textOut)
	}
	// 非法格式回退 text 并提示
	logFormat = "yaml-ish"
	fallback := captureStderr(t, func() {
		setupLogger()
		slog.Info("after-fallback")
	})
	if strings.Contains(fallback, `"after-fallback"`) || !strings.Contains(fallback, "未知 --log-format") {
		t.Fatalf("unknown format must fall back to text with warning: %s", fallback)
	}
	logFormat = "text"
	setupLogger() // 恢复默认,避免影响其它测试
}
