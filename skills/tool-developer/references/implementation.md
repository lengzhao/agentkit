# 原生工具实现

## 目录与注册

```
plugins/tool/<name>/
├── <name>.go      # Config、Deps、New 构造函数、handler
└── register.go    # init() + pluginkit.Register
```

`register.go`：

```go
package mytool

import "github.com/lengzhao/pluginkit"

func init() {
    pluginkit.Register("tool/my-tool", New)
}
```

kind 命名：`tool/<小写-连字符>`，与 `pluginkit.Register` 第一个参数一致。

在 AgentKit 仓库新增包后执行 **`go generate ./...`**，将 blank import 写入 `plugins/all.go`；否则 `init()` 不会执行，kind 无法装配。

## 单工具模板

参考 `plugins/tool/finish/finish.go`：

```go
package mytool

import (
    "context"
    "fmt"

    "github.com/lengzhao/agentkit"
    "github.com/lengzhao/agentkit/cap/workspace"
)

type Config struct {
    TimeoutSeconds int `json:"timeoutSeconds,omitempty"`
}

type Deps struct {
    Workspace workspace.Service `json:"workspace"`
}

type Input struct {
    Query string `json:"query" jsonschema:"What to look up"`
}

type Output struct {
    Result string `json:"result"`
}

func New(cfg Config, deps Deps) (agentkit.Tool, error) {
    if deps.Workspace == nil {
        return nil, fmt.Errorf("tool/my-tool requires workspace")
    }
    return agentkit.NewTool[Input, Output]("my_tool", func(ctx context.Context, in Input) (Output, error) {
        // 业务逻辑
        return Output{Result: in.Query}, nil
    }).
        Description("One-line description for the model.").
        Build()
}
```

构造函数签名只能是 `New()`、`New(cfg Config)`、`New(cfg, deps Deps)` 三种之一；依赖通过 **Deps struct** 注入，不从全局变量或 context 偷拿服务。

## 多工具 ToolPack

参考 `plugins/tool/fs/fs_workspace.go`：在 `New` 里用多个 `agentkit.NewTool` 构建，最后 `agentkit.Pack(read, write, ...)` 返回 `ToolPack`。

## Input Schema 约定

- JSON Schema 由输入类型 `In` 自动推导（`json` tag 定字段名，`jsonschema` tag 定描述）。
- 无 `omitempty` / `omitzero` 的字段为 **required**。
- handler 输出：`string` 原样返回；其他类型 JSON 序列化后给模型。
- handler 返回 `error` 时，错误文本会作为 tool result 给模型（不 panic）。
- 需要自定义 schema 时用 `.Schema(...)` 覆盖。

## Context 常用键

从 `runtime/rctx` 读取当前执行上下文：

| 键 | 类型 | 用途 |
|---|---|---|
| `rctx.SessionIDFromContext(ctx)` | `SessionID` | 当前 conversation（历史/锁 key） |
| `rctx.AgentIDFromContext(ctx)` | `AgentID` | 当前 agent |
| `rctx.PlatformFromContext(ctx)` | `string` | 当前 platform |
| `rctx.UserIDFromContext(ctx)` | `string` | 当前用户 |

需要 session 历史或写事件时，通过 `deps.sessionStore` 注入 `agentkit.SessionStore`。

## 动态工具 ToolProvider

仅当工具列表在运行时变化（读 JSON、远程发现）时实现 `ToolProvider`：

```go
type Provider struct { /* ... */ }

func (p *Provider) ListTools(ctx context.Context) ([]agentkit.Tool, error) {
    // 每次 turn 可重新发现；通常内部有缓存 + 显式 reload 入口
}
```

参考 `plugins/tool/mcp/mcp.go`、`plugins/tool/openapi/openapi.go`。维护磁盘配置比写 ToolProvider 简单时，优先 MCP / OpenAPI。
