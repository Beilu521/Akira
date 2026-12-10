# Akira 平台部署指南

> 适用范围:阶段 2-6 的新平台链路(Incident/Job、诊断引擎、证据快照、start/stop/status)。
> 旧链路命令(demo/watch/serve 等)不受本文档影响,回归行为保持不变。

## 1. 形态与前提

| 形态 | 网络外呼 | 容器 | 适用场景 |
|------|----------|------|----------|
| **Lite**(默认/硬策略) | 零(有凭据也不外呼) | 无 | 演示、开发机、单机离线闭环 |
| **Full** | 仅 LLM API(凭据从环境读取) | Docker 按需创建一次性容器 | 真实取证诊断 |

依赖:Go 1.26+ 构建;Full 形态需 Docker 引擎可执行文件。

## 2. 快速开始(Lite,单命令闭环)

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
