package app

// 模型输入脱敏(任务8):送入模型前对告警文本执行确定性脱敏,
// 原始证据受控保存于快照,展示与审计走证据引用。

import "regexp"

var (
	emailPattern = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	ipv4Pattern  = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	bearerToken  = regexp.MustCompile(`(?i)(token|secret|password|api[_-]?key)["':=\s]+\S+`)
)

// RedactForModel 脱敏邮箱、IPv4 与疑似凭据赋值;不影响证据快照原文。
func RedactForModel(s string) string {
	s = bearerToken.ReplaceAllString(s, "$1=***")
	s = emailPattern.ReplaceAllString(s, "***@***")
	s = ipv4Pattern.ReplaceAllString(s, "***.***.***.***")
	return s
}
