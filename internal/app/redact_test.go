package app

// 任务8:模型输入脱敏。

import (
	"strings"
	"testing"
)

func TestRedactForModel(t *testing.T) {
	in := "user a@b.com from 10.1.2.3 failed, token=sk-abc123, retry"
	out := RedactForModel(in)
	if strings.Contains(out, "a@b.com") || strings.Contains(out, "10.1.2.3") {
		t.Fatalf("email/ip leaked: %s", out)
	}
	if !strings.Contains(out, "token=***") {
		t.Fatalf("token not masked: %s", out)
	}
}
