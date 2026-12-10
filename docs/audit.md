# 审计与整合依据

本仓库（akira-platform，开发分支 develop）是 Akira 智能运维平台整合工作的开发副本，基座为旧版 akira-reference 源码。

## 依据文件

- 整合计划与审计结论：《Akira-智能运维平台开发与深度优化手册》（位于 C:\Users\beilu\Desktop\Backlog\），含已核实问题清单 A01–A16、目标架构、Incident/Evidence 契约、状态机与分阶段实施计划。
- 审计副本：C:\Users\beilu\Desktop\Backlog\akira-manual-audit\（含 sandbox-agent 与 akira-reference 源码提取）。审计副本仅作对照，不是整合成品。

## 输入哈希（与手册 §2.1 比对通过）

- akira-reference.zip：769E78E3793EDCFE0041E57C680976B6661D7B91A061148BE5C4190280DD861F
- sandbox-agent.zip：931E711A84955461D2BA787286CE0E14CF0AC5A76DA6A19089708FCF4ED5FD8D

## 阶段 0 结论

两项目 test/vet/race 全部通过，清凭据 Mock compare 与手册实测一致，详见 docs/baseline.md。阶段 1（关键正确性修复 A01/A02/A03/A07/A12）为下一步。

## 纪律约束

- 完成标准以手册 §1 为准：Lite 离线可演示、Full 显式真实依赖、报告引用可核验证据。
- 性能数字仅在实测后写入文档；不得把计划中的能力写成已交付。
- 每阶段以可审查小提交推进，先补失败用例再修实现。
