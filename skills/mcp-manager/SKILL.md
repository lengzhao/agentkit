---
name: mcp-manager
description: 在 AgentKit 中接入 MCP 服务、维护 mcp.json、限制可用工具或排查 /mcp 刷新和命名问题。
---

# MCP 配置指南

## 运行态约定

MCP 配置在**进程启动时**由 `mcp.default` 读取并缓存在内存。改完 `mcp.json` 后请用户执行 **`/mcp -u`** 重读配置并重新发现工具；也可用 **`/mcp add [-g] <name> <json>`** 写入并探活（缺 `env:` 时会保留配置并提示 `/env add`，配好后 `/mcp -u`；其它失败回滚）。不要声称工具已刷新，直到用户确认已执行 `/mcp -u` 或 `/mcp add` 成功。

**凭证顺序**：可先用 **`/env add mcp.<server> KEY=VALUE`** 写入 scoped 密文（不依赖 manifest）；也可先 **`/mcp add`** 写入 server 配置再按提示补 `/env add`，最后 **`/mcp -u`**。

## 文件布局

顶层 `mcpServers`，格式与 Cursor 一致。默认只加载 `global:mcp.json`（`~/.agentkit/mcp.json`）。

L0 已显式指定 files。要加载本地文件，按 coding preset 同时设置 `enableLocal: true` 和 `files: [local:mcp.json, global:mcp.json]`。`/mcp add` 默认写 local，`-g` 写 `global:mcp.json`；`enableLocal` 关闭时只能用 `/mcp add -g`。

先命中者赢（按 server 名去重）。部分 preset 可能叠加其他路径，以 `mcp.default.config.files` 为准。路径经 workspace 解析，可用 `local:` / `global:` 前缀。

## 工作流

1. 确认目标租户、传输方式和服务来源。只允许所需工具；本地登记不可用时不要自动扩大到全局。stdio 会启动子进程，先检查 command、args 和环境变量。
2. 新增或修改时读[服务配置示例与字段](references/servers.md)。选择修改已加载文件后刷新，或用 /mcp add 登记，避免重复写入。
3. 核对工具列表、前缀和允许范围。获准联调时用只读请求验证，不把发现成功当作调用成功。

## 动态工具命名

`<prefix><原始MCP工具名>`，例如 `github__search`。模型看到的是各 MCP server 的原生 input schema。

## 注意

- 密钥用 `env:VAR_NAME` 引用，不写明文 secret。
- 单个 server 连不上时跳过并 `slog.Warn`，不影响其他 server。
- 多租户下 MCP 客户端池按 `(租户键, server 名)` 分槽。
