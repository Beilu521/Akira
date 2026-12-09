# sandbox-agent

把一条运维告警变成带证据引用的结构化诊断报告。取证命令只运行在一次性、无网络的 Docker 容器内。

## 架构

每条告警按三级分流：

1. **react** — ReAct 循环，模型自主决定每一步取证
2. **workflow**（默认）— 检索 runbook 语料，命中可执行条目则顺序执行确定性 checklist；每步仍是沙箱内命令，输出按规则提取证据行，最后一次 LLM 调用合成结论；未命中自动回落到 plan
3. **plan** — Plan-Execute-Replan：一次 LLM 调用生成取证计划，顺序执行，全部失败时携带失败上下文重规划一次，再合成结论

检索器为进程内词袋余弦索引（万级语料内够用）；`Retriever` 接口边界允许平滑替换为远端向量库。

## 安全模型

Agent 层永不接触宿主机 shell，只提供容器内 `sh -c` 字符串：

1. **黑名单前置校验** — 危险命令在容器外即被拒绝（不可重试，错误原文回灌对话）
2. **一次性容器** — `--rm --network=none --read-only --cap-drop=ALL --security-opt no-new-privileges --memory 256m --pids-limit 64`，证据目录只读挂载
3. **输出截断** — 结果回传 LLM 前限长

## 使用

```bash
# 安装（一次性，命令名 akira）
go install .

# 零配置冒烟：mock LLM + mock 沙箱，clone 后一条命令
akira demo

# 真实链路
akira diagnose --alert examples/alert.json --exec mock   # 真 LLM（需环境变量）+ mock 沙箱
akira diagnose --alert examples/alert.json               # 真沙箱，需本机 Docker
akira diagnose --alert examples/alert.json --mode plan   # 强制 plan-execute-replan
akira compare --alert examples/alert.json                # 三种模式同输入对比

# 未安装时用源码方式
go run . demo
```

## 托盘常驻模式（Windows）

```bash
# 无控制台二进制：双击启动 → 右下角托盘出现 AKIRA 图标，无需保留终端
go build -ldflags "-H windowsgui" -o akira-tray.exe .

# 拉起（也可从 PowerShell：Start-Process .\akira-tray.exe）
.\akira-tray.exe                     # 无参数自动进托盘
.\akira-tray.exe tray --exec mock    # 显式托盘 + mock 沙箱
```

行为：每 5 秒轮询 `alerts/` 目录，新增告警 JSON 自动诊断，报告落 `reports/`，托盘气泡通知。
右键菜单：立即诊断（示例告警）/ 打开报告目录 / 退出。退出唯一入口 = 菜单「退出」。
窗口进程被强杀时托盘图标会残留，鼠标悬停即消失（Windows 行为，无需处理）。

接真实 LLM（OpenAI 兼容接口）：`OCAGENT_BASE_URL` / `OCAGENT_API_KEY` / `OCAGENT_MODEL`

## 测试

```bash
go test ./...
```

全部走 Mock 执行器与 Mock LLM，零 Docker 依赖、零网络依赖、结果可复现。
