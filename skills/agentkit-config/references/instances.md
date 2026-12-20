# 实例和覆盖示例

## 常用实例 id

按当前依赖图中的实例 id 编写最小覆盖。

| 实例 id | 作用 | 典型 override |
|---|---|---|
| `workspace.default` | global/local 根与 scope | `scope: local` |
| `llm.gpt` | OpenAI 兼容端点 | `models`、`baseUrl`、`apiKeyRef` |
| `agent.assistant.default` | 主 agent（交互 coding，无 turn-continue） | `model`、`retry` |
| `agent.worker.default` | 自主 worker agent | 同 assistant，但 `hooks.worker` 含 `hook/turn-continue` |
| `tools.default` | 工具集与策略 | 增删 `deps.tools`、挂 `dynamicTools` |
| `prompt.default` | system prompt 拼装 | 调整 `deps.sections` |
| `skills.default` | skill 目录 | `dirs` 叠加路径 |
| `sessionStore.default` | 会话持久化 | `dir`、`maxLoadedEvents` |
| `runner.default` | 并发与 session 语义 | `sessionScope`、`maxConcurrentTurns`、`inject`、`defaultTimezone` |
| `platform.default` | 入口形态 | `platform/cli`、`platform/worker` 等 |
| `credentials.default` | 密钥解析 | `.env` 文件列表 |
| `mcp.default` | MCP 配置文件列表 | `files` 路径；`enableLocal` 开启 local |
| `openapi.default` | OpenAPI 索引文件列表 | `files` 路径 |

## 最小 override 示例

### IM 多用户 inject

```yaml
runner.default:
  config:
    inject:
      - sender_id
      - sender_name
      - platform
      - chat_id
      - timestamp
      - task_id
    defaultTimezone: Asia/Shanghai
```

内置项：`sender_id`、`sender_name`、`sender_email`、`mentions`、`platform`、`chat_id`、`timestamp`、`task_id`、`trace_id`、`language`、`custom.*`，或任意 `MessageEvent.Envelope.Metadata` 键名。`sender_name` / `sender_email` 由各 platform 入站时写入 Metadata（Lark/Slack 查询用户 API；chat-api 由 `X-Chat-API-User-Name` / `X-Chat-API-User-Email` header 提供）。`mentions` 由 Lark/飞书/Slack 解析消息内 @ 提及用户后写入（含 user/open_id、姓名、邮箱）。

### 切换模型

L0 主助手使用 llm.fallback。切换到已登记的模型时直接修改主助手的 model；新增供应商时还需核对路由、凭据和回退链。

```yaml
agent.assistant.default:
  config:
    model: gpt-5.4-mini
```

### 项目 coding

```yaml
workspace.default:
  use: workspace/default
  config:
    scope: local

# fs / shell 默认 root 与 workDir 均为 work，通常无需覆盖。
```

### 自定义 system prompt

```yaml
prompt.default:
  use: prompt/assembler/default
  deps:
    sections:
      - prompt.custom.default
      - prompt.agents-md.default
      - prompt.skills.default
      - prompt.subagents.default

prompt.custom.default:
  use: prompt/section/static
  config:
    name: custom-instructions
    content: |
      你是一名资深 Go 工程师。
      - 优先最小化 diff
      - 修改后运行测试再声称完成
```

## Preset 速查

改 preset 需修改进程启动参数（`-config`）并重启：

| preset | 场景 |
|---|---|
| `coding.yaml` | 项目目录交互 coding |
| `autonomous.yaml` | 自主长跑（turn-continue、todo/finish） |
| `worker.yaml` | headless 一次性（需链 `autonomous`） |
| `daemon.yaml` | 固定间隔守护（需链 `autonomous`） |
| `cron.yaml` | 日历 cron + 自主排期（需链 `autonomous`） |
| `web.yaml` | 网络搜索 + 抓取 |
| `multi-tenant.yaml` | 多租户 IM 隔离 |

链式示例：`-config presets/autonomous.yaml,presets/worker.yaml`
