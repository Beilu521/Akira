package app

// D01:结构化日志来源适配 —— JSON 日志行在进入检测管线前归一化为统一文本,
// 让现有正则规则直接命中 msg 内容;非 JSON/坏 JSON 原样放行,绝不因适配层丢行。
// 来源身份仍由文件路径/k8s:// 前缀决定,适配层不改变归属。

import (
	"encoding/json"
	"strings"
)

// jsonLogFields 是归一化时提取的常见结构化字段(有限集合,不透传任意键)。
var jsonLogFields = []string{"level", "component", "service", "pod", "container", "source"}

// NormalizeSourceLine 把一行来源文本归一化为检测管线输入(D01):
//   - JSON 对象且含 msg → "JSON level=<lv> component=<c> pod=<p> msg=<原文>"
//   - 其它(纯文本/坏 JSON/数组) → 原样返回
//
// msg 原文完整保留在归一化行内,证据与告警的可读性不降级。
func NormalizeSourceLine(line string) string {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		return line
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return line // 坏 JSON:按纯文本处理,不报错不丢行
	}
	msg := asText(obj["msg"], obj["message"])
	if msg == "" {
		return line // 没有 msg 的 JSON 不是日志行,原样放行
	}
	var b strings.Builder
	b.WriteString("JSON")
	for _, key := range jsonLogFields {
		if v := asText(obj[key]); v != "" {
			b.WriteString(" " + key + "=" + strings.ReplaceAll(v, " ", "_"))
		}
	}
	b.WriteString(" msg=" + msg)
	return b.String()
}

// asText 取第一个非空字符串字段。
func asText(vals ...any) string {
	for _, v := range vals {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
