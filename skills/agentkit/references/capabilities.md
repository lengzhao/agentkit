# 从需求选择组合

路径相对于目标 AgentKit 源码根。表内 yaml 文件位于 presets/，按从左到右的顺序传给 -config。先读对应文件的前置条件，再判断与已有 overlay 是否冲突。

| 需求 | 优先选择 | 需要核对 |
|---|---|---|
| 更换模型 | agent.assistant.default.config.model、llm.router 和目标 provider | 模型 ID 在 provider 的 models 中可用；检查 fallback、review、摘要及多模态需求 |
| 项目开发 | coding.yaml | 本地 MCP、OpenAPI、skills 目录的信任范围 |
| 对外 HTTP 服务 | chat-api.yaml | 监听、认证、会话和租户来源 |
| 飞书或 Slack | feishu.yaml 或 slack.yaml | 对应平台凭据、入站白名单、投递路由与可用命令 |
| 外部 MCP 服务 | mcp.default，专项 mcp-manager | 文件作用域、allowTools、凭据引用 |
| 已有 REST 接口 | openapi.default，专项 openapi-manager | 独立 spec、operationId、allowOperations、认证和身份绑定 |
| 固定步骤、有条件分支 | tool.workflow.default，专项 workflow-manager | workflow__文件名，步骤可见工具由 tools.runtime.workflow 决定 |
| 独立角色处理子任务 | examples/agents、subagent-smoke.yaml | 委派深度、子 Agent 工具集与会话边界；固定流程优先 workflow |
| 无人值守一次任务 | autonomous.yaml → worker.yaml | 白名单、终止条件、失败输出；避免交互审批 |
| 按日历或间隔运行 | autonomous.yaml → cron.yaml 或 daemon.yaml | 时区、重复执行、重启恢复和投递对象；先手动试跑 |
| 多租户与进程隔离 | multi-tenant.yaml、sandbox.yaml | 分别核对租户根和 Linux 沙箱依赖，避免共享凭据和可写根 |
| 自有 Go 逻辑 | [插件开发](plugins.md)，专项 tool-developer | 先确认现有协议无法表达业务行为 |

例：飞书机器人只查订单。选飞书入口，使用 OpenAPI 仅允许查询订单的 operationId，按可信身份绑定租户。检查主工具集，移除无关的 Shell、文件写入、委派和可绕过限制的工作流。分别验证允许的查询和越权拒绝，再在获准的测试会话验证回复路由。
