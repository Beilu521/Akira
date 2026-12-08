package main

import (
	"encoding/json"
	"fmt"
	"os"
)

// Alert 是单次诊断的输入事件。
// 恒定必填字段不加 omitempty,条件可选字段加,避免零值污染序列化输出。
type Alert struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Source   string `json:"source,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Time     string `json:"time,omitempty"`
}

// loadAlert 读取并校验告警文件,必填字段缺失直接拒绝。
func loadAlert(path string) (Alert, error) {
	var a Alert
	b, err := os.ReadFile(path)
	if err != nil {
		return a, fmt.Errorf("read alert file: %w", err)
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return a, fmt.Errorf("parse alert JSON: %w", err)
	}
	if a.ID == "" || a.Title == "" {
		return a, fmt.Errorf("alert missing required fields id/title")
	}
	return a, nil
}

// prompt 把告警渲染为注入 LLM system 消息的文本。
func (a Alert) prompt() string {
	return fmt.Sprintf("[ALERT %s]\nseverity: %s\ntitle: %s\nsource: %s\ntime: %s\ndetail: %s",
		a.ID, orDash(a.Severity), a.Title, orDash(a.Source), orDash(a.Time), orDash(a.Detail))
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
