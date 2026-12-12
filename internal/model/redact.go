package model

// 确定性脱敏规则(B05):邮箱、IPv4、疑似凭据赋值。
// 共享于 app(告警/通知)与 executor(送模型的证据正文),
// 保证各出站目的地用同一套规则,不出现"模型侧脱敏、通知侧泄漏"。

import "regexp"

var (
	RedactEmail = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	RedactIPv4  = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	// 凭据值遇 JSON 结构符(引号/逗号/花括号)或空白即停,避免吞掉后续字段(B05 修复)
	RedactBearer = regexp.MustCompile(`(?i)(token|secret|password|api[_-]?key)["':=\s]+[^"'{}\s,]+`)
)

// RedactText 对一段文本执行确定性脱敏;原始证据保存在受控快照,不在此改动。
func RedactText(s string) string {
	s = RedactBearer.ReplaceAllString(s, "$1=***")
	s = RedactEmail.ReplaceAllString(s, "***@***")
	s = RedactIPv4.ReplaceAllString(s, "***.***.***.***")
	return s
}
