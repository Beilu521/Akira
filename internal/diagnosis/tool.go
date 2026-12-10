package diagnosis

import (
	"context"

	"akira-reference/internal/llm"
)

// Tool 是全部工具的统一接口,Engine 只面向该接口调度。
// internal/executor.SandboxExecTool 按同签名实现本接口(Go 结构化接口)。
type Tool interface {
	Name() string
	Description() string
	Schema() map[string]any
	Execute(ctx context.Context, args string) (string, error)
}

// Toolbox 维护工具注册表:注册即暴露给模型,按名取用。
type Toolbox struct {
	tools map[string]Tool
	defs  []llm.ToolDefinition
}

// NewToolbox 构造空工具箱。
func NewToolbox() *Toolbox {
	return &Toolbox{tools: map[string]Tool{}}
}

func (tb *Toolbox) Register(t Tool) {
	tb.tools[t.Name()] = t
	tb.defs = append(tb.defs, llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        t.Name(),
			Description: t.Description(),
			Parameters:  t.Schema(),
		},
	})
}

func (tb *Toolbox) Get(name string) (Tool, bool) {
	t, ok := tb.tools[name]
	return t, ok
}

func (tb *Toolbox) Defs() []llm.ToolDefinition { return tb.defs }
