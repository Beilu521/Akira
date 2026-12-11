# Akira 平台安全说明

> 描述阶段 2-6 平台链路的安全边界与验收证据。旧链路不在本文档范围。

## 1. 威胁模型要点

诊断链路会把**告警文本、取证输出**交给 LLM,并允许模型发起取证动作。
需要防守的面:

1. 模型输出的命令/参数不可信(提示注入、幻觉路径、危险命令);
2. 容器与宿主的边界;
3. 证据的完整性(报告结论必须可追溯到快照);
4. 凭据与配置边界;
5. 库与 CLI 的职责边界(库不做副作用决策)。

## 2. 取证执行:三道闸门

| 闸门 | 内容 | 代码位置 |
|------|------|----------|
| 1. 前置校验 | 动作白名单(search_lines/tail_lines/count_lines/list_evidence),命令式字段(command/shell/cmd/argv)直接拒绝;单命令模式另有黑名单(rm -rf /、mkfs、dd of=/dev/*、fork 弹、sudo、iptables 等) | `internal/executor/policy.go`、`blacklist.go` |
| 2. 一次性隔离容器 | `--rm --network=none --read-only --cap-drop=ALL --security-opt no-new-privileges --memory 256m --pids-limit 64`;证据快照只读挂载,唯一可写点是 32m 内存盘 | `internal/executor/docker.go`、`sandbox_exec.go` |
| 3. 输出限长 | 每路输出流式硬上限(默认 64KB),写满即终止进程;回传 LLM 前再截断 | `executor.go(limitWriter)`、`Truncate` |

- 模型**永远不产生宿主命令行**:只提供 action/evidence_id/受限参数;
  路径由程序从证据清单解析,`SafeJoin` 拒绝绝对路径、盘符、上级逃逸与设备路径。
- Lite 路径用 Go 原生实现同一 argv 契约,零进程派生、零网络。
- 超时/取消/输出洪水后,容器清理使用**独立短 context** 执行 `docker rm -f`,
  不复用已取消的诊断 context;容器名携带任务 ID 可追溯。

## 3. 证据完整性

- 采集即快照:源文件复制进快照目录(临时文件→原子改名),清单原子发布,
  记录 SHA256 与行数;快照发布后只读。
- 报告校验(`internal/diagnosis/report_validate.go`):必填字段、severity 枚举(P0-P3)、
  长度上限、证据引用存在性。
- **伪造证据 → needs_review**:校验失败不阻断主链路,任务与事件进入 needs_review,
  原始报告 JSON 作为受限副本持久化(validation 字段记录问题),等待人工复核;
  绝不把校验失败的报告伪装成 succeeded。

## 4. 凭据与配置边界

- LLM 凭据只从环境变量读取(OCAGENT_*),不落配置文件、不进日志;
  CLI(cmd 层)是唯一读环境的位置,内部库不读取隐式环境变量。
- Lite 硬策略:即使环境残留凭据也零外呼(mock 硬离线),禁止 Docker 与外部服务端。
- 配置解析拒绝未知字段;路径相对配置目录解析;非法值(零 worker、负值等)启动期拒绝。

## 5. 数据目录控制面

- 实例锁 `akira.lock` 持有实例 ID 与控制 token;停止请求必须回传匹配 token,
  否则被忽略 —— 不按进程名杀进程、不裸信 PID 文件。
- 单写连接 + WAL;迁移以编号版本管理,幂等可重放。

## 6. 库纪律(纵深防御的进程内部分)

`internal/{diagnosis,executor,runbook,evidence,llm,storage,app}` 一律:
不调用 `os.Exit`、不解析 flags、不读取隐式环境变量;装配在 `internal/app`,
入口在 `cmd/akira`。错误不静默吞掉:数据库不可写、迟到结果、锁冲突都显式报错。

## 7. 阶段 7 增量安全边界

- **K8s 采集器**:只调用 `kubectl --namespace <ns> get events/get pods`
  (只读 get,`--request-timeout=10s`);需要命名空间级 events/pods 读权限;
  不执行 apply/delete/exec 类操作;采集结果进入与文件日志相同的三闸门管线。
- **审批记账**:审批只写入 approvals 台账(谁、何时、批准了报告的哪条动作),
  不触发任何自动修复/容器执行;重复审批与越界动作显式拒绝。
- **仪表盘/MCP**:REST 全部只读;唯一写接口是 `POST /api/approve`(仅记账);
  MCP 平台工具(platform_status/platform_incident)同样只读,
  不暴露 stop/approve —— 工具暴露讲最小权限。
- **通知**:Lite 硬策略下通知只记账(`suppressed`);仅 Full + 显式 webhook_url
  才外发,载荷只含事件 ID/任务 ID/报告摘要截断文本。

## 8. 已知边界(诚实清单)

- 至少一次执行 + owner/attempt 幂等写回;对外部 LLM 不承诺端到端 exactly-once。
- 证据协议的 workflow/plan 引擎改版(每步声明 action_id)在 §7 优化路线中,当前
  runbook 步骤仍以单命令形态经三闸门执行。
- Full 链路的真实 Docker/LLM 集成冒烟依赖带 Docker 的 CI 环境;
  本地单测以进程级行为与固定 argv 契约覆盖。
