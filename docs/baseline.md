# 基线冻结记录（阶段 0）

日期：2026-12-10
基座：akira-reference（ZIP 审计副本提取），module akira-reference，go 1.26.5
整合来源：sandbox-agent（module akira，go 1.24，无第三方依赖）
执行机：Windows/amd64，go version go1.26.5 windows/amd64

## 输入完整性

| 输入 | SHA-256 前缀 | 校验结果 |
|---|---|---|
| akira-reference.zip | 769E78E3…DD861F | 与手册 §2.1 一致 |
| sandbox-agent.zip | 931E711A…5FD8D | 与手册 §2.1 一致 |

## 验证原始结果（本副本实测）

| 命令 | 项目 | 结果 |
|---|---|---|
| go test ./...（非缓存 -count=1） | sandbox-agent | ok akira 0.886s，退出码 0 |
| go vet ./... | sandbox-agent | 退出码 0 |
| go test -race ./... | sandbox-agent | ok（race 无告警），退出码 0 |
| go test ./...（-count=1） | akira-reference | 15 个包全部 ok，退出码 0 |
| go vet ./... | akira-reference | 退出码 0 |
| go test -race ./... | akira-reference | 全部 ok（cmd/akira 32.552s），退出码 0 |
| 清凭据 Mock compare | sandbox-agent | react llm=2/tool=1、workflow 命中 rb-disk-full llm=1/tool=2、plan llm=2/tool=2，与手册 §2.2 一致，退出码 0 |
| go build ./cmd/akira | akira-reference | 退出码 0，产物 26,378,240 字节 |

环境变量清空方式：当前 shell 设置 `OCAGENT_API_KEY=''`、`OCAGENT_BASE_URL=''`，仅影响子进程演示环境。

## 已知限制与偏差

1. 审计副本的 .git 提取不完整，`go build` 的 VCS 戳记报 exit status 128；构建使用 `-buildvcs=false` 规避。这是提取过程问题，不是源码缺陷。
2. race 通过仅覆盖测试执行路径，不证明不存在并发缺陷。
3. 真实 LLM 与真实容器隔离未在本轮运行，不能声称通过。
4. 性能数字未测量，不填写虚构值。

## 回滚

本副本来自审计 ZIP 提取，原 ZIP 未改动；开发过程中任何失败以原 ZIP 或本 baseline 提交为准回滚。

## 下一阶段

阶段 1（先修关键正确性）待启动：A01 工具调用 ID、A02 Docker 退出码、A03 输出无界缓冲、A07 Watcher 可取消、A12 Mock 选择显式化；先补失败用例再修实现，验收见手册 §10。
