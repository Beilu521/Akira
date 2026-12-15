# Akira

本地智能日志诊断平台：盯住日志文件，发现异常，固定证据，查清根因。

Go 单进程实现。规则引擎对日志流做初筛，可疑内容触发事件并绑定不可变证据快照，诊断引擎（ReAct / Workflow / Plan 三种模式）调用取证工具分析根因，报告经确定性校验通过后才算数——每条结论都附带可重算哈希的证据引用。

## 工作原理

```
日志流 ─► watcher(tail 状态机) ─► 规则引擎(预编译正则)
        ─► 事件归并 ─► 诊断任务(SQLite 可靠队列:租约/重试)
        ─► 证据快照(只读挂载) ─► 诊断引擎(Lite 原生取证 / Full Docker 沙箱)
        ─► 报告校验(引用归属+哈希) ─► succeeded / needs_review
```

几个关键设计：

- **双层架构**：正则初筛处理全部日志流（实测约 282 万行/秒），LLM 只分析被命中的少量事件，成本可控。
- **证据绑定**：每个任务绑定发布时点的不可变快照，报告引用必须属于本任务快照且哈希可重算，模型不能凭空引用。
- **确定性校验**：报告的严重级别、引用范围、可见性由程序校验，格式问题进人工复核而非伪装成功。
- **动作白名单**：模型只能提出检索/读行等只读取证动作，路径由程序解析；Full 模式在 Docker 容器内执行（只读挂载、禁网、非 root、cap-drop=ALL）。
- **可靠调度**：owner/attempt 条件写回 + 租约恢复，崩溃后任务按原快照续跑，迟到写回被拒。

## 快速开始

需要 Go 1.26+。一条命令离线体验（零配置、零外部依赖，自带三类演示日志）：

```bash
go run ./cmd/akira quickstart
```

终端会实时打印每条事件的诊断结论、根因、证据行和修复建议，`Ctrl+C` 停止。

使用真实 LLM 时先初始化配置（问答式生成 `configs/config.yaml` 并测试连通性）：

```bash
go run ./cmd/akira init
```

LLM 为 OpenAI 兼容接口，也可用环境变量 `AKIRA_BASE_URL` / `AKIRA_API_KEY` / `AKIRA_MODEL` 覆盖。没有 API Key 时加 `--mock` 用内置假模型走完整链路。

## 常用命令

| 命令 | 作用 |
|------|------|
| `akira quickstart` | 一键离线演示：自带日志、实时打印诊断报告 |
| `akira init` | 问答式生成配置并测试 LLM 连通性 |
| `akira demo` | 跑一次内置演示，验证安装 |
| `akira watch <文件…>` | 常驻监控日志（支持多文件与通配符），`--tui` 终端仪表盘 |
| `akira analyze <文件>` | 对单个日志做一次性诊断，`--out` 存为 md |
| `akira start / status / stop` | 平台实例生命周期（实例锁 + 控制 token 优雅停机） |
| `akira status --incident <id>` | 查看事件详情、任务、证据与报告 |
| `akira approve / approvals` | 修复建议审批记账（只记账，不自动执行） |
| `akira retry --incident <id>` | 复核后重跑诊断（同快照或重新采证） |
| `akira playbook --incident <id>` | 输出人工修复预案（证据依据/前置条件/回滚） |
| `akira runbook-candidates` 等 | 复盘知识候选的增查与批准/退役 |
| `akira audit` | 查看审批/重试审计台账 |
| `akira cost` | 扫描/命中/告警/token 成本报告 |
| `akira serve` | HTTP 控制台 + REST API + Prometheus 指标 |
| `akira mcp` | MCP 服务器（供 Claude Desktop 等客户端调用） |
| `akira history / eval / version` | 历史告警 / 规则评测 / 版本 |

全局参数：`--config` 指定配置、`--verbose` 调试日志、`--mock` 离线模式、`--log-format json` 结构化日志。

## 配置示例

```yaml
mode: lite            # lite=离线硬策略(禁 Docker/外呼); full=允许真实模型与容器
storage: { path: data/akira.db }
watch: { paths: [logs/app.log] }
diagnosis:
  mode: workflow      # react | workflow | plan
  workers: 2
executor: { type: mock, image: alpine:3.20 }
llm:                  # OpenAI 兼容;mock 模式忽略
  base_url: "https://api.openai.com/v1"
  api_key: "sk-xxx"
  model: "gpt-4o-mini"
notifications: { enabled: false, webhook_url: "", alert_on_detect: false }  # alert_on_detect: 事件入库即发"已检测"通知,不等 AI 诊断完成
```

Lite 模式有真实凭据也保持零外呼；Full 模式缺依赖会明确报错而不是静默降级。完整字段见 [docs/使用说明.md](docs/使用说明.md)。

## 平台控制台

```bash
akira start --config configs/platform.yaml   # 前台运行
akira status --data-dir data                 # 状态与事件历史
```

`mode: full` 且 `server.enabled` 时同端口提供单页仪表盘、只读 REST API 与 `/metrics`。访问控制：`auth_token`（operator，可查询可审批）、`viewer_token`（仅查询），默认监听 127.0.0.1。

## 构建

```bash
make build           # 编译 → bin/akira
make release         # Windows / Linux / macOS 三平台 → dist/
make test            # 全量测试(不调真实 LLM)
```

## 测试

```bash
go test ./...        # 22 包全量
go test -race ./...  # 竞态检测
```

覆盖规则热更新、tail 状态机（fuzz 不变量）、租约竞态、迟到写回拒绝、Docker 容器隔离（`go test -tags=docker_integration ./internal/executor`，需本机 Docker）与端到端场景回放。评测集与数字见 [docs/validation/platform-evaluation.md](docs/validation/platform-evaluation.md)。

## 文档

- [docs/使用说明.md](docs/使用说明.md) — 安装、命令、配置与 FAQ
- [docs/deploy.md](docs/deploy.md) — 部署、升级与备份恢复
- [docs/security.md](docs/security.md) — 威胁模型与安全边界

## License

MIT
