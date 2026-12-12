package app

// 模型输入脱敏:转发到共享的 model.RedactText(B05),
// 与证据正文/通知/导出使用同一套规则。原始证据受控保存于快照。
import "akira-reference/internal/model"

// RedactForModel 脱敏邮箱、IPv4 与疑似凭据赋值;不影响证据快照原文。
func RedactForModel(s string) string { return model.RedactText(s) }
