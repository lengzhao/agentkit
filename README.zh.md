# AgentKit

**[English](README.md)** | **中文**

基于 [pluginkit](https://github.com/lengzhao/pluginkit) 的 Go Agent Harness 运行时。通过 YAML 配置装配 Runner、Platform、Loop、Agent、工具与策略，支持交互式 REPL、自主长跑、子 Agent 委派、MCP、Slack/飞书/ACP 接入与 headless 守护等多种运行形态。

## 特性

- **插件化装配** — 79 个已注册 Plugin Kind，L0 默认配置 + L1 overlay 按需覆盖
- **Coding Agent 闭环** — 文件读写、Shell、策略审批、Session 持久化（jsonl）
- **自主运行** — `hook/turn-continue` 续跑、todo/finish 收尾、token 阈值压缩、崩溃恢复
- **子 Agent 委派** — `agents/*.md` 定义子 agent，主 agent 只读回结论
- **自我学习** — `/learn` 管理 `memory.md`，Grounded Dreaming 巩固短期信号，Skill Workshop 生成可审阅技能提案
- **网络能力** — HTTP 抓取、Exa 搜索、向用户提问（HIL）
- **接入与观测** — Slack、飞书、HTTP 调试台、Langfuse；`platform/multiplex` 多通道聚合；stdio ACP 对外暴露 AgentKit 或调用远程 ACP Agent（如 Cursor CLI）。见 [presets 接入表](presets/README.zh.md#接入与观测)
- **Headless 模式** — worker（一次性）、timer（固定间隔）、cron（日历 + 自主排期）
- **Web 管理台** — 装配树编辑、结构诊断、试装配与 build 校验

## 架构概览

```mermaid
flowchart TB
  subgraph entry["进程入口"]
    CLI["cmd/agent"]
    MGR["-manager Web UI"]
  end

  subgraph spine["Spine"]
    R["Runner"]
    P["Platform<br/>(cli / worker / timer / multiplex)"]
    L["Loop"]
    A["Agent<br/>(coding / …)"]
  end

  subgraph deps["依赖组件"]
    LLM["LLM Provider"]
    TOOLS["Tools Runtime"]
    SESS["Session Store"]
    HOOK["Hooks"]
    POL["Policy / Approval"]
  end

  CLI --> R
  MGR -.->|配置编辑| R
  R --> P
  P --> L
  L --> A
  A --> LLM
  A --> TOOLS
  A --> SESS
  A --> HOOK
  TOOLS --> POL
```

配置模型：`config.base.yaml`（L0 随仓库发布）+ `config.yaml` 或 `presets/*.yaml`（L1 overlay，后者覆盖前者）。实例图由 `pluginkit/build` 构造，root id 为 `runner.default`。

## 快速开始

使用 AI 编程助手？安装 [AgentKit Skill](skills/README.md)，按需选择 preset、嵌入 Go 服务或开发插件。

### 环境要求

- Go 1.26+
- OpenAI 兼容 API Key（冒烟 preset 可跳过）

### 安装与运行

```sh
git clone https://github.com/lengzhao/agentkit.git
cd agentkit

export OPENAI_API_KEY=sk-...

# 交互式 REPL
go run ./cmd/agent

# 带首条消息进入 REPL
go run ./cmd/agent "帮我看看这个项目结构"

# 项目目录 coding preset
go run ./cmd/agent -config presets/coding.yaml "你的任务"

# 无 API Key 本地冒烟（scripted LLM）
go run ./cmd/agent -config presets/smoke-no-api-key.yaml,skills/agentkit/assets/chat.yaml,skills/agentkit/assets/assistant.yaml,skills/agentkit/assets/demo.yaml
```

### 本地配置

复制示例配置为 L1 override（已在 `.gitignore` 中）：

```sh
cp config.example.yaml config.yaml
```

`-config` 支持逗号分隔的多个 overlay，按顺序合并，后面的覆盖前面的：

```sh
go run ./cmd/agent -config presets/autonomous.yaml,presets/worker.yaml "一次性任务"
```

## 常用场景

| 场景 | 命令示例 |
|---|---|
| 交互式 coding | `go run ./cmd/agent -config presets/coding.yaml` |
| 自主长跑 | `go run ./cmd/agent -config presets/autonomous.yaml "多轮任务"` |
| 子 Agent 委派 | `go run ./cmd/agent "让 researcher 调研 …"`（L0 默认；冒烟见 `presets/subagent-smoke.yaml`） |
| 自我学习 | REPL 内执行 `/learn`、`/learn dream run`、`/learn skill 部署检查清单` |
| 网络搜索 + 抓取 | `export TAVILY_API_KEY=...` 后 `-config presets/web.yaml` |
| Headless 批处理 | `-config presets/autonomous.yaml,presets/worker.yaml` |
| 定时守护 | `-config presets/autonomous.yaml,presets/cron.yaml` |
| 配置管理 Web UI | `go run ./cmd/agent -manager -addr :8080` |

完整 preset 索引见 [presets/README.zh.md](presets/README.zh.md)（[English](presets/README.md)）。

## 项目结构

```
agentkit/
├── cmd/agent/          # 主入口（REPL / headless / -manager）
├── config.base.yaml    # L0 默认装配
├── presets/            # 场景 L1 overlay
├── runtime/            # Runner、Loop、Platform 及 cap 对应实现（session、telemetry、filesystem…）
├── plugins/            # 工具、Hook、Policy、Prompt、learning 等插件实现
├── cap/                # 可替换能力接口与 DTO（workspace、compaction、telemetry…）
├── examples/
│   └── agents/         # 子 Agent 定义示例
├── skills/             # AgentKit 接入与运行时管理技能
└── docs/               # 架构与设计文档（中文）
```

## 文档

- 英文索引：[docs/README.md](docs/README.md)
- 详细设计（中文）：[docs/README.zh.md](docs/README.zh.md)

建议阅读顺序：

```mermaid
flowchart LR
  A["plugin-catalog<br/>插件边界"] --> B["go-agent-harness-architecture<br/>实现细节"]
  B --> C["roadmap<br/>现状与规划"]
```

| 文档 | 说明 |
|---|---|
| [go-agent-harness-architecture.zh.md](docs/go-agent-harness-architecture.zh.md) | 完整架构：Runner、Spine、装配模型、生命周期 |
| [plugin-catalog.zh.md](docs/plugin-catalog.zh.md) | Plugin Kind 目录与分阶段落地 |
| [roadmap.zh.md](docs/roadmap.zh.md) | 现状基线与路线图 |
| [guides/learning-dreaming.zh.md](docs/guides/learning-dreaming.zh.md) | 自我学习：Dreaming、Dream Diary、Skill Workshop |
| [guides/](docs/guides/) | 场景专题：自主运行、多租户、工具、人机交互等 |

## 开发

```sh
# 运行测试
go test ./...

# 新增插件后更新 blank import
go generate ./...

# 查看日志（默认写入 ~/.agentkit/agent.log）
tail -f ~/.agentkit/agent.log
```

插件通过 `pluginkit.Register(kind, New)` 注册；构造函数支持 `(Config, Deps)` 形态，依赖由配置中的 `deps` 字段注入。

## 外部参考

| 项目 | 说明 |
|---|---|
| [pluginkit](https://github.com/lengzhao/pluginkit) | 插件注册与实例图构建 |
| [DeepSeek Harness](https://github.com/deepseek-ai/deepseek-harness) | Agent Harness 参考实现 |
| [Pi](https://github.com/earendil-works/pi) | Coding Agent 扩展模型参考 |

## License

[MIT](LICENSE)
