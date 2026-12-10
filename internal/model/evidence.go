package model

// EvidenceRef 是一条证据引用(手册 §5.3):LLM 只能引用已有 ID 与范围,不得自行创造文件名。
// 校验器确认引用属于本事件本次快照、范围有效、摘录匹配(手册 §8.5)。
type EvidenceRef struct {
	ID           string `json:"id"`
	SnapshotID   string `json:"snapshot_id"`
	RelativePath string `json:"relative_path"`
	StartLine    int64  `json:"start_line"`
	EndLine      int64  `json:"end_line"`
	SHA256       string `json:"sha256"`
	Excerpt      string `json:"excerpt"`
}
