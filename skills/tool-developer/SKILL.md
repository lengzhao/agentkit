---
name: tool-developer
description: 在 AgentKit 中编写或测试原生 Go Tool、ToolPack 和 ToolProvider，包括注册 kind、输入 schema 和挂载工具。已有 MCP 服务或 REST 接口优先用对应接入技能。
---

# 开发 AgentKit Go 工具

需要进程内业务逻辑、强类型输入或会话依赖时使用原生工具。已有 MCP 服务、REST 接口或固定步骤可先评估动态工具与 workflow。

## 三种返回类型

| 返回类型 | kind 示例 | 挂载槽位 |
|---|---|---|
| `agentkit.Tool` | `tool/finish`、`tool/todo` | `deps.tools` |
| `agentkit.ToolPack` | `tool/fs-workspace` | `deps.toolPacks` |
| `agentkit.ToolProvider` | `tool/mcp`、`tool/openapi` | `deps.dynamicTools` |

大多数新工具是单工具 `Tool` 或多工具 `ToolPack`。

1. 按[实现模板](references/implementation.md)定义 Config、Deps、输入输出和构造函数。区分注册 kind、配置实例 ID、模型工具名。
2. 下游应用在自己的模块中注册并导入插件包。仅向 AgentKit 仓库贡献时运行 go generate 更新 plugins/all.go 和 go run ./scripts/gen-config-catalog 更新配置目录。
3. 按[挂载与测试](references/wiring.md)追加到目标 Agent 的工具集，保留现有权限策略。检查实际调用结果和拒绝路径。仓库内运行 scripts/test.sh unit，涉及装配再运行 scripts/test.sh integration。
4. Go 变更需重新编译并部署。只改外部 YAML 时重启后检查工具是否可见。

## 设计原则

- **构造函数轻量**：不启动 goroutine、不读全局配置、不向 bus 注册。
- **返回模型可见纯文本**：`Tool.Call` 输出即模型看到的内容；审计信息走 tool runtime 的 `Audit` 字段，不由 handler 写 session。
- **拒绝走 Policy**：危险操作通过 `policy/*` 插件拦截，不在 tool handler 里静默吞掉。
- **日志用 `slog`**：Warn 级别记录可恢复异常（如单个远端连不上），不 println。
- **依赖 cap 接口**：路径解析用 `workspace.Service`，密钥用 `credentials`，不硬编码 `~/.agentkit`。
- **超时由 runtime 管**：在 `tools/runtime` 的 `defaultTimeoutSeconds` / `toolTimeouts` 配置，handler 内另设 HTTP 超时除外。
