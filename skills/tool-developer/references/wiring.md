# 挂载与验证

## 挂载到配置

在 `config.base.yaml`、preset 或 `config.yaml` 增加实例，并挂到 `tools.default`：

```yaml
tool.my-tool.default:
  use: tool/my-tool
  config:
    timeoutSeconds: 30
  deps:
    workspace: workspace.default

tools.default:
  deps:
    tools+: [tool.my-tool.default]
```

L0 的 tools.default 使用 tools/deferred。沿用现有 use，使用 tools+ 追加。直接赋值 tools 会替换列表，改 use 则需要重新声明整个实例。

子 agent 工具集是独立实例 `tools.subagent.default`，默认不含 `delegate`；新工具若只给主 agent 用，只挂 `tools.default`。

## 单元测试

下例假定测试已准备 workspace.Service 类型的 ws；直接构造工具，无需完整 Runner。

```go
func TestMyTool(t *testing.T) {
    tool, err := New(Config{}, Deps{Workspace: ws})
    if err != nil {
        t.Fatal(err)
    }
    ctx := agenttest.TurnContext(agentkit.SessionID("test"), agentkit.AgentID("test"))
    out := agenttest.CallTool(t, ctx, tool, `{"query":"hello"}`)
    if !strings.Contains(out, "hello") {
        t.Fatalf("unexpected: %s", out)
    }
}
```

需要 tool runtime（policy、超时）时用 `agenttest.ToolsRuntime`；端到端用 `agenttest.NewScriptedAgent` + `agenttest.RunTurn`（见 `testing/smoke/tool_test.go`）。

文件类工具测试优先用 `tool/fs-memory`（`NewFSMemory`），避免碰真实磁盘。
