# AgentKit 文档

**[English](README.md)** | **中文**

基于 [pluginkit](https://github.com/lengzhao/pluginkit) 的 Go Agent Harness 运行时。

项目 README：[English](../README.md) · [中文](../README.zh.md)

## 文档结构

```
docs/
├── README.md                         # English index
├── README.zh.md                      # 本页：索引与快速开始
├── go-agent-harness-architecture.zh.md  # 架构与装配模型
├── plugin-catalog.zh.md              # Plugin Kind 目录
├── roadmap.zh.md                     # 现状与规划
├── agentkit-sharing.zh.md            # 技术分享稿（插件 / Go / 扩展）
├── migration-turn-envelope.zh.md     # TurnEnvelope 迁移与 L0 配置对照
└── guides/                           # 场景专题
    ├── autonomous-run.zh.md          # 自主运行
    ├── subagent.zh.md                # 子 Agent 委派
    ├── agent-chain.zh.md             # Agent 链式编排（agent/chain）
    ├── workflow.zh.md                # Workflow 编排（tool/workflow，设计）
    ├── multi-tenant.zh.md            # 多租户
    ├── tools.zh.md                   # 网络工具 + MCP
    ├── platform-interaction.zh.md    # Permission / HIL
    ├── schedule-timer.zh.md          # 一次性提醒 Timer 设计（草案）
    ├── learning-dreaming.zh.md       # Dreaming / Dream Diary / Skill Workshop
    ├── config-simplification.zh.md   # 用户配置简化方案与路线
    ├── testing.zh.md                 # 测试分层与 CI
    └── e2e-scenarios.zh.md           # E2E 场景梳理与用例目录
```

Preset 用法见 [presets/README.zh.md](../presets/README.zh.md)（[English](../presets/README.md)）。

工作目录与附件：[工作目录作用域与入站附件](guides/workspace-scopes.zh.md)。

实时交互：[豆包实时语音与视频接入（调研与设计草案）](guides/doubao-realtime.zh.md)。

具体方案：[实时语音接口与插件装配设计](superpowers/specs/2026-12-10-realtime-voice-design.md)。

实施规划：[实时语音开发顺序与验收标准](superpowers/plans/2026-12-10-realtime-voice.md)。

## 快速开始

```sh
export OPENAI_API_KEY=sk-...
go run ./cmd/agent                                          # REPL
go run ./cmd/agent -config presets/coding.yaml "你的任务"    # 项目 coding
go run ./cmd/agent -config presets/coding-smoke.yaml "..."  # 无 key 冒烟
go run ./cmd/agent -config presets/autonomous.yaml "..."    # 自主运行
go run ./cmd/agent -config presets/slack.yaml               # Slack
go run ./cmd/agent -config presets/feishu.yaml              # 飞书
go run ./cmd/agent -config presets/chat-api.yaml            # HTTP 调试台
go run ./cmd/agent -config presets/langfuse.yaml "hello"    # Langfuse
go run ./cmd/agent -manager                                 # Web 工作台
```

新增插件后：`go generate ./...`

## 阅读顺序

```mermaid
flowchart LR
  A["plugin-catalog"] --> B["architecture"]
  B --> C["roadmap"]
  C --> D["guides/ 按需"]
```

1. [plugin-catalog](plugin-catalog.zh.md) — 有哪些 kind
2. [architecture](go-agent-harness-architecture.zh.md) — Runner / Loop / Policy 语义
3. [roadmap](roadmap.zh.md) — 缺口与优先级
4. [guides/](guides/) — 按场景深入
