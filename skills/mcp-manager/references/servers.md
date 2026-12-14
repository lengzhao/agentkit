# MCP 服务配置示例与字段

## mcp.json 示例

```json
{
  "mcpServers": {
    "github": {
      "command": "docker",
      "args": ["run", "-i", "--rm", "ghcr.io/example/github-mcp"],
      "env": { "GITHUB_TOKEN": "env:GITHUB_TOKEN" },
      "prefix": "github__",
      "allowTools": ["search", "get_file"],
      "denyTools": ["delete_repo"],
      "timeoutSeconds": 60
    },
    "filesystem": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-filesystem", "/path/to/allowed/dir"]
    },
    "remote": {
      "url": "http://127.0.0.1:8080/mcp",
      "type": "sse"
    },
    "agenthub": {
      "transport": "streamable-http",
      "url": "env:AGENTHUB_MCP_URL",
      "headers": {
        "X-agenthub-apikey": "env:AGENTHUB_API_KEY"
      }
    },
    "local": {
      "url": "unix:///tmp/agentkit-mcp.sock:/mcp",
      "type": "streamable-http"
    }
  }
}
```

## 字段说明

| 字段 | 说明 |
|---|---|
| `command` / `args` | stdio 子进程 MCP server |
| `env` | 环境变量；值可为 `env:NAME`，经 credentials 解析 |
| `url` | HTTP/SSE 端点，或 Unix socket `unix:///<socket>[:/<http-path>]`（如 `unix:///tmp/mcp.sock:/mcp`，省略 HTTP 路径时为 `/`）。`sse` 与 streamable HTTP 都支持。值可为 `env:NAME` |
| `type` | `sse`、`http` / `streamable` / `streamable-http`；留空时先 streamable 再 SSE |
| `transport` | `type` 的别名 |
| `headers` | 每次请求都带上的静态 header；值可为 `env:NAME` |
| `prefix` | 工具名前缀，默认 `<serverName>__` |
| `allowTools` / `denyTools` | 原始 MCP 工具名白/黑名单 |
| `bind` | 从 `context` 透传到 MCP server（`header` / `meta` / `env`）；见 `docs/guides/tools.zh.md` |
| `timeoutSeconds` | 单次调用墙钟超时 |

每个 server 须提供 `command`（stdio）或 `url`（远程）之一。
