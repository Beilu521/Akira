package main

import "context"

// Tool 是全部工具的统一接口,Engine 只面向该接口调度。
type Tool interface {
	Name() string
	Description() string
	Schema() map[string]any
	Execute(ctx context.Context, args string) (string, error)
}

// Toolbox 维护工具注册表:注册即暴露给模型,按名取用。
type Toolbox struct {
	tools map[string]Tool
	defs  []ToolDef
}

func NewToolbox() *Toolbox {
	return &Toolbox{tools: map[string]Tool{}}
}

func (tb *Toolbox) Register(t Tool) {
	tb.tools[t.Name()] = t
	tb.defs = append(tb.defs, ToolDef{
		Type: "function",
		Function: FuncDef{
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

func (tb *Toolbox) Defs() []ToolDef { return tb.defs }
