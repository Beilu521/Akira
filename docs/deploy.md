# Akira 平台部署指南

> 适用范围:阶段 2-6 的新平台链路(Incident/Job、诊断引擎、证据快照、start/stop/status)。
> 旧链路命令(demo/watch/serve 等)不受本文档影响,回归行为保持不变。

## 1. 形态与前提

| 形态 | 网络外呼 | 容器 | 适用场景 |
|------|----------|------|----------|
| **Lite**(默认/硬策略) | 零(有凭据也不外呼) | 无 | 演示、开发机、单机离线闭环 |
| **Full** | 仅 LLM API(凭据从环境读取) | Docker 按需创建一次性容器 | 真实取证诊断 |

依赖:Go 1.26+ 构建(编译期第三方库);打包成单文件二进制后运行时零外部依赖。Full 形态另需 Docker 引擎可执行文件与真实 LLM 凭据。

**模式能力矩阵(A10):**

| 能力 | Lite | Full |
|------|------|------|
| LLM | 强制 mock(有凭据也忽略) | mock 或 real(real 缺 BaseURL/Key 时装配期直接报错,不静默降级) |
| 执行器 | 强制 mock(Native Go 读快照) | mock 或 docker(只读挂载 /evidence,固定隔离参数) |
| embedding 检索 | 禁止(配置层拒绝) | 可选(需 real 凭据) |
| 通知 webhook | 禁止(配置层拒绝,只记账不外发) | 可配置外发 |
| K8s 采集 | 禁止(配置层拒绝) | 可启用(需只读 kubeconfig) |
| HTTP 控制台 | 禁止 server.enabled(零监听) | 可启用(server.addr + 可选 auth_token) |

配置优先级与校验:`--lite` CLI 标志强制离线,`mode: lite` 单独写在配置里同样触发
`validateConfig` 拒绝 real/docker/webhook/k8s/embedding 组合;相对路径一律按配置文件目录解析。
有效模式在启动日志与 `status`(实例锁 lite 标记)中展示,运行时可用 `Runtime.LLMMode()` 读取。

## 2. 快速开始(Lite,单命令闭环)

最省事的是零配置一键入口(自带演示日志、不写外部配置文件):

```bash
akira quickstart                 # 或 go run ./cmd/akira quickstart / make quickstart
akira status --data-dir .akira/data
```

下面是手动准备配置文件与日志的替代流程(要自定义监控目标时用):

```bash
# 1) 构建并准备演示配置
go build -o akira ./cmd/akira
cp configs/platform.example.yaml configs/platform.yaml

# 2) 启动(前台阻塞;示例日志含磁盘满/OMEM 症状)
./akira start --config configs/platform.yaml

# 3) 另开终端:查看状态 / 停止
./akira status --data-dir configs/data
./akira stop --data-dir configs/data

# 4) 停止后仍可查历史与报告
./akira status --data-dir configs/data
./akira status --data-dir configs/data --incident <incident-id>
```

启动即 ready 的条件:配置校验通过 → 实例锁获取 → 数据库迁移完成 → 规则编译通过 →
watch 日志文件存在 → 任务恢复完成。任一失败按逆序释放资源并以非零码退出。

## 3. 配置要点(configs/platform.yaml)

- **路径解析**:所有相对路径相对**配置文件所在目录**解析,与 cwd 无关。
- **凭据**:不写入配置文件。Full+real 需要环境变量:
  `OCAGENT_BASE_URL`、`OCAGENT_API_KEY`、`OCAGENT_MODEL`(可选)。
  缺凭据时 Full+real **直接报错**,不会静默降级为 mock。
- **Lite 硬策略**:`--lite` 启动参数会拒绝并强制改写 `llm.provider=real`、
  `executor.type=docker`、`server.enabled=true`。
- **校验**:未知 YAML 字段、零 worker、负值、重复 watch 路径、重复规则 ID 均在启动期拒绝。

## 4. 数据与升级

- 数据目录(`storage.path` 的父目录)包含:
  `akira.db`(平台库,SQLite/WAL)、`akira.lock`(实例锁)、`evidence/`(证据快照)。
- **迁移**:新表(incidents/diagnosis_jobs/diagnosis_attempts/reports)由编号迁移 +
  `schema_migrations` 管理,首次打开自动执行、幂等可重放。
- **升级前备份**:`cp akira.db akira.db.bak`(WAL 模式下先停实例再备份)。
- 旧库(alerts.db 等)只读兼容保留,新平台链路不写入旧表。

## 5. 停止与实例身份

- `akira stop --data-dir <dir>` 读取实例锁中的控制 token 并写入停止请求;
  实例轮询到 token 匹配的请求后优雅关停(停采集 → 取消在途 → 关库 → 释放锁)。
- 不按进程名杀进程,不裸信 PID;token 不匹配的请求会被忽略。
- 异常退出残留锁文件时:确认进程已死后手工删除 `akira.lock`。

## 6. 可观测性

- 指标(内存累计;full+`server.enabled=true` 时经 `/metrics` 暴露):
  - `akira_platform_incidents_total{status}`
  - `akira_platform_diagnosis_duration_seconds{mode,result}`
  - `akira_platform_llm_calls_total{mode}`
  - `akira_platform_evidence_snapshot_bytes_total`
- 状态查询:`akira status --data-dir <dir> [--incident <id>]`(重启后历史仍可查)。
- 过程日志:runtime/scheduler 前缀行;CLI 控制台输出。

## 7. 回滚与切换

- **Full → Lite**:停实例,改配置或加 `--lite` 重启;Lite 恒零网络、无 Docker。
- **新链路 → 旧链路**:停实例即可;旧命令(demo/watch/serve)完全独立可用,
  新平台表不影响旧表读写。
- **发布纪律**:Full 链路未完成真实 LLM/Docker 冒烟前,不标注为生产形态;
  mock 报告不得标记为 Full 产出。

## 8. 阶段 7 增强(全部独立里程碑)

- **HTTP 仪表盘**:`server.enabled=true`(仅 Full)后在 `server.addr` 同端口提供
  单页仪表盘与只读 REST(`/api/incidents`、`/api/incident/{id}`、`/api/jobs`、
  `/api/notifications`、`/api/approvals`),`/metrics` 同端口。
  生产建议仅绑定 `127.0.0.1`。
- **通知 jobs**:终态事件自动产生通知流水;`notifications.webhook_url` 配置后
  Full 模式 POST 事件摘要;Lite/未配置只记账(`suppressed`),绝不外呼。
- **审批修复**:`akira approve --incident <id> --action <n> --approver <name>`
  为报告建议动作记账;`akira approvals` 查台账;仪表盘同入口。
  **审批只记录授权,不自动执行任何修复动作。**
- **K8s 采集**:`watch.k8s.enabled=true`(仅 Full,kubectl 需已配置 kubeconfig)。
  资源与权限声明:命名空间级 `get events`/`get pods`(只读),轮询归一化进检测管线。
  Lite 硬策略直接拒绝。
- **embedding 混合检索**:`llm.embedding.enabled=true`(仅 Full+real 凭据)。
  runbook 检索升级为"向量+TF-IDF"混合(alpha 可调);语料向量化在装配期完成,
  失败即启动失败;查询期失败自动降级纯 TF-IDF,链路不死。
- **MCP**:`akira mcp --data-dir data` 在原 MCP 服务器上追加只读工具
  `platform_status`/`platform_incident`,供 MCP 客户端查询事件与报告。
- **托盘(Windows)**:`akira tray --data-dir data` 常驻托盘展示实例状态与
  事件计数气泡;退出托盘不影响平台实例。其他平台返回 ErrUnsupported。

回滚:以上均为可选开关;关闭配置项即回到阶段 6 行为,数据库新表
(notifications/approvals)保留不影响旧路径。
