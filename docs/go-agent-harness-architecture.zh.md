# Go Agent Harness 架构文档

本文描述 `github.com/lengzhao/agentkit` 的 Go Agent 运行时设计。项目使用 `github.com/lengzhao/pluginkit` 作为插件装配基础设施：`pluginkit` 负责插件类型注册、配置解析和实例图构建；`agentkit` 只在其上提供 Agent 语义、运行时接口和开发者体验。

相关参考：[plugin-catalog.zh.md](plugin-catalog.zh.md)（Plugin Kind 目录与分阶段范围）、[roadmap.zh.md](roadmap.zh.md)（现状与规划）。

## 1. 设计目标

平台面向三类使用者：

- **插件作者**：用少量 Go 代码增加工具、模型提供方、策略判定和能力实现。
- **应用组装者**：通过配置选择插件、模型、工具集、权限策略和运行模式。
- **运行时维护者**：保持 Agent Loop、Session、Tool、LLM、Policy 等语义稳定，同时复用 `pluginkit` 的装配边界。

核心原则：

- **复用 pluginkit**：底层插件类型注册使用 `pluginkit.Register`，配置识别使用 `pluginkit/config`，实例图构建使用 `pluginkit/build`。
- **Agent 语义上移**：`agentkit` 不再自建通用 registry、service container 或 Mount 协议，只定义 Tool、LLM、Policy、Hook、Session、Agent 等语义接口。
- **构造期注入**：插件依赖通过 `Deps` struct 注入，字段用 `json` tag 对齐配置中的 `deps`，请求路径不查服务容器。
- **插件包隔离**：`plugins/*` 子包之间不得直接 import；跨插件协作通过配置图 `deps` 注入 `cap/*` 或根包 `agentkit` 接口。共享实现放 `runtime/*`，类型契约放 `cap/*`。
- **Runner 驱动运行时**：Runner 建模为 root plugin，启动时通过 `build.Build[agentkit.Runner](ctx, graph, "runner")` 构造完整实例图；Platform 负责消息入口，Loop 负责循环调度，Agent 位于 Loop 下方并依赖 LLM / Tools。
- **类型优先**：插件构造函数返回具体类型或接口实现，`pluginkit/build` 做静态和运行时类型检查；工具输入输出继续由 Go 类型表达。
- **模型可见即记录**：任何进入模型请求的内容都必须能从 Session 日志重建。
- **先单包，后拆分**：一个能力只有一个 provider 或 consumer 时允许单包实现；出现多个 provider 或 consumer 时再拆 Definition / Provider / Consumer。

运行时永远不解释 `.go` 源码。开发态使用文件监听触发 `go run` 重启；生产态运行已构建的二进制或容器镜像。

## 2. 核心术语

执行层新增的身份与委派边界见 [同步子执行 scope](child-execution.zh.md) 和 [执行架构统一设计](plans/2026-10-28-execution-unification-design.md)。已落实的基础职责：

- `rctx.SessionContext` 是历史/cwd/epoch 快照；`cap/execution.Identity` 是单次调用及父/root 归属，两者独立。
- `runtime/execution` 管理同步子执行生命周期；`runtime/permission` 代理父审批；`runtime/rctx` 只读写上下文。
- `runtime/subagent` 内共享执行流程负责上下文派生、超时、完整消息传递、输出转发与结果读取，inprocess/configured-agent 分别负责构造与 backend 能力。
- 旧 Spawner、临时历史键和 Execution 快照 API 保持兼容。异步旧行为有显式兼容策略，独立 job owner 尚未实现。

后续目录固定快照、持久角色、状态事件和 router 按统一设计接入，不在 backend 中各自再造会话控制与目录解析。

`agentkit` 的配置模型建立在 `pluginkit` 的实例图之上。用户配置描述要构造哪些实例以及它们之间的依赖，Agent 运行时只消费构造完成后的语义接口。

| 术语 | 含义 |
|---|---|
| **Plugin Kind** | Go 包在 `init()` 中通过 `pluginkit.Register(kind, New)` 注册的插件类型，例如 `runner`、`platform/cli`、`loop/default`、`agent/coding`、`llm/openai-compatible`、`tool/fs-workspace`。 |
| **Plugin Use** | 配置中的一次插件使用，包含 `use`、可选 `id`、`config` 和 `deps`。 |
| **Plugin Instance** | `build.Build` 成功构造出的实例，拥有稳定 `id`、`use` 和 Go 值。 |
| **Root Plugin** | 实例图入口。AgentKit 进程的 root id 通常是 `runner`，返回值实现 `agentkit.Runner`。 |
| **Deps** | 插件构造函数的第二个参数 struct，用字段类型和 `json` tag 声明依赖。 |
| **Capability Interface** | Agent 能力的 Go 接口，例如 `workspace.Service`、`shell.Executor`、`llm.Provider`。 |
| **Runtime Component** | Platform、Loop、Agent、Tool、LLM provider、Policy、Hook、Session backend 等被 Runner root 依赖和组合的语义组件。 |
| **Feature** | `agentkit` 配置层的可复用片段，最终会展开为 `pluginkit` 可识别的实例图；Feature 本身不注册 Go 插件类型。 |
| **Resolved Graph** | Preset、Feature、override 合并后的 `pluginkit` 实例图，供构建、诊断和测试使用。 |

`pluginkit` 的三层边界必须保持清晰：

- 根包 `github.com/lengzhao/pluginkit` 只提供 `Register`、`Lookup` 和 `Spec`。
- `github.com/lengzhao/pluginkit/config` 只识别 `PluginUse`，不查注册表、不调用构造函数。
- `github.com/lengzhao/pluginkit/build` 负责根据 root id 构造实例图，做依赖注入、拓扑排序和类型检查，但不解释 Agent 业务字段。

## 3. 插件作者体验

插件作者直接使用 `pluginkit.Register` 登记构造函数。`agentkit` 可以提供辅助构造器，降低 Tool、Policy、Hook 的样板代码，但这些辅助 API 最终仍返回普通 Go 值，由 `pluginkit` 统一装配。

`pluginkit` 支持的构造函数形态固定为：

```go
func New() (T, error)
func New(cfg Config) (T, error)
func New(cfg Config, deps Deps) (T, error)
```

构造函数只做轻量初始化和依赖组装，不读取全局配置、不启动无 owner 的 goroutine、不向全局 bus 注册回调。需要生命周期的组件实现 `agentkit.StartStop`，由 Runner root 在构建完成后统一启动和停止。

### 3.1 工具插件

文件类工具只做模型面（分页、edit 匹配、输出格式），字节读写经 `deps.fs` 注入 `cap/filesystem.Service`。标准实现是 `filesystem/local`（workspace 路径 + `.gitignore`）；换 S3 或远程盘时另注册 `filesystem/<name>`，工具 kind 不变。

`cap/filesystem.Service` 契约要点：

- 路径 slash 分隔、相对后端根；`global:`/`local:` 前缀由实现支持（`filesystem/local` 委托 `workspace.Resolve` 做双根路由，且不受自身 root confinement 限制）。
- not-found 统一约定 `errors.Is(err, os.ErrNotExist)`，实现不得包成不透明错误。
- `Write` 必须原子（local=temp+rename；对象存储=单次 PUT），父前缀按需创建；`WithPerm(0o600)` 仅供 secrets 类文件，对象存储可忽略。已解析的宿主机绝对路径（session sidecar）复用同包 `WriteAtomic`，不经 `Service`。
- `Append` 供 diary/ledger 等追加流；对象存储可以读改写实现。
- `DirEntry.ModTime` / `Info.ModTime` 供 ingest 排序。

状态插件全部经 `deps.fs` 注入：memory、learning（dreaming/workshop/review sidecar）、skills、schedule、credentials、mcp、openapi、agent/acp-remote 接 `filesystem.local.state`（root="."，workspace 根）；prompt/agents-md、tool/send 因传宿主机绝对路径而接 unrestricted 的 `filesystem.local.default`。豁免（宿主机语义保留 os 直调）：`acpremote/convert.go` 的 ACP `fs/read|write_text_file` 协议面、shell 类插件的子进程 cwd `MkdirAll`。

```go
package fs

import (
    "context"

    "github.com/lengzhao/agentkit"
    "github.com/lengzhao/agentkit/cap/filesystem"
    "github.com/lengzhao/pluginkit"
)

type Config struct {
    MaxBytes int `json:"maxBytes"`
}

type Deps struct {
    FS filesystem.Service `json:"fs"`
}

type ReadInput struct {
    Path string `json:"path" jsonschema:"File path relative to the filesystem root"`
}

func init() {
    pluginkit.Register("tool/fs-workspace", New)
}

func New(cfg Config, deps Deps) (agentkit.Tool, error) {
    read, err := agentkit.NewTool[ReadInput, string]("read", func(ctx context.Context, input ReadInput) (string, error) {
        data, err := deps.FS.Read(ctx, input.Path)
        if err != nil {
            return "", err
        }
        return string(data), nil
    }).Description("Read a text file.").Build()
    if err != nil {
        return nil, err
    }
    return read, nil
}
```

工具插件作者声明自身 kind、配置、依赖和 typed handler。单工具插件返回 `agentkit.Tool`，多工具插件返回 `agentkit.ToolPack`，动态发现工具的插件返回 `agentkit.ToolProvider`。依赖来自 `Deps`，不是从 `context.Context` 或包级变量中查找。`Tool.Call` 返回模型可见的纯文本；JSON Schema 由输入类型生成，执行顺序由 Tool Runtime 控制。

### 3.2 模型提供方

```go
func init() {
    pluginkit.Register("llm/openai-compatible", New)
}

func New(cfg Config) (agentkit.LLMProvider, error) {
    return newProvider(cfg)
}
```

模型提供方只实现流式接口；鉴权、重试、限流、日志和 Session 事件由 `agentkit` 的 LLM Runtime 适配器统一处理。

### 3.3 策略插件

拒绝、询问与允许只通过 Policy Plane 返回 `Decision`。策略插件作为普通 `pluginkit` 实例返回 `agentkit.Policy`，最终由 Agent 依赖并注入统一 Policy Runtime。

```go
func init() {
    pluginkit.Register("policy/deny-dangerous-shell", New)
}

func New() (agentkit.Policy, error) {
    return agentkit.PolicyFunc(evaluateShell), nil
}

func evaluateShell(_ context.Context, in agentkit.PolicyInput) agentkit.Decision {
    if in.ToolCall == nil || in.ToolCall.Name != "bash" {
        return agentkit.Allow()
    }
    var args struct {
        Command string `json:"command"`
    }
    if err := json.Unmarshal(in.ToolCall.Input, &args); err != nil {
        return agentkit.Deny("invalid shell arguments")
    }
    if args.Command == "rm -rf /" {
        return agentkit.Deny("dangerous shell command")
    }
    return agentkit.Allow()
}
```

观察或改写已允许的调用使用 typed hook，见 [5.4](#54-typed-hooks) 与 [5.5](#55-工具执行路径)。hook 不是拒绝通道，插件作者不调用 `next()`。

### 3.4 能力 Provider

只有跨多个插件共享、且需要换实现的能力才注册 Provider。例如工作区根路径解析：

```go
func init() {
    pluginkit.Register("workspace/default", New)
}

type Config struct {
    GlobalRoot string `json:"globalRoot"`
    LocalRoot  string `json:"localRoot"`
}

func New(cfg Config) (workspace.Service, error) {
    return newDefaultWorkspace(cfg)
}
```

Provider 实现 `cap/*` 里的能力接口。Consumer（如 `tool/fs-workspace`、`tool/shell-bash`）通过 `deps` 注入接口，不依赖具体 Provider kind。

## 4. 总体分层

```mermaid
flowchart TB
  subgraph devkit["AgentKit Developer Kit"]
    ToolAPI["Tool Builder"]
    ProviderAPI["Provider Helpers"]
    HookAPI["Typed Hooks"]
    TestKit["Test Kit"]
    ImportGen["Import Generator"]
  end

  subgraph plugin["PluginKit Assembly"]
    Registry["pluginkit.Register / Lookup"]
    ConfigParse["pluginkit/config.Parse"]
    Build["pluginkit/build.Build"]
    InstanceGraph["Root Instance Graph"]
  end

  subgraph spine["AgentKit Runtime"]
    Runner["Runner Root Plugin"]
    Platform["Platform Ingress"]
    Loop["Loop Runtime"]
    Agent["Agent Runtime"]
    Session["Session Log"]
    Prompt["Prompt Assembly"]
    Tools["Tool Runtime"]
    LLM["LLM Runtime"]
    Policy["Policy Runtime"]
    Hooks["Hook Runtime"]
  end

  subgraph packs["Capability Packs"]
    FS["Filesystem"]
    Shell["Shell"]
    Sandbox["Sandbox"]
    Web["Web"]
    Approval["Approval"]
    Subagent["Subagent"]
    Compaction["Compaction"]
  end

  subgraph host["Host Adapters"]
    CLI["CLI"]
    HTTP["HTTP API"]
    SDK["SDK / RPC"]
    Worker["Worker"]
  end

  devkit --> plugin
  plugin --> spine
  Runner --> Platform
  Runner --> Loop
  Loop --> Agent
  Loop --> Session
  Agent --> Prompt
  Agent --> Tools
  Agent --> LLM
  spine --> packs
  host --> Platform
```

| 层 | 职责 | 稳定性 |
|---|---|---|
| AgentKit Developer Kit | 给插件作者的 Tool、Policy、Hook、测试与 import 生成辅助 | 可以快速迭代 |
| PluginKit Assembly | 注册插件类型、解析实例图、构造 root plugin、注入 deps | 跟随 `pluginkit` |
| AgentKit Runtime | Runner、Platform、Loop、Agent、Session、Prompt、Tools、LLM、Policy、Hooks | 稳定扩展 |
| Capability Packs | 文件、命令、沙箱、Web、审批、子 Agent、压缩 | 可插拔 |
| Host Adapters | CLI、HTTP、SDK、Worker | 可替换 |

## 5. PluginKit 装配模型

AgentKit 不再设计独立 Micro Kernel。装配期稳定性取决于三条不变量：`init()` 只注册 kind 和构造函数；依赖只通过 `Deps` struct 注入；请求路径不做服务定位。

### 5.1 插件注册

插件类型通过 `pluginkit.Register(kind, constructor)` 注册。非法 kind、重复 kind 或不符合签名的构造函数会 panic，适合在 `init()` 中尽早失败。

```go
func init() {
    pluginkit.Register("runner", NewRunner)
    pluginkit.Register("platform/cli", NewCLIPlatform)
    pluginkit.Register("loop/default", NewLoop)
    pluginkit.Register("agent/coding", NewAgent)
    pluginkit.Register("llm/openai-compatible", NewOpenAI)
    pluginkit.Register("tool/shell-bash", NewShellBash)
}
```

注册规则：

- `init()` 只调用 `pluginkit.Register`，不读取配置、不连接外部系统、不启动 goroutine。
- `kind` 使用稳定命名，例如 `runner`、`platform/cli`、`loop/default`、`agent/coding`、`llm/openai-compatible`、`tool/fs-workspace`、`policy/deny-dangerous-shell`。
- 同一个 kind 在一个进程内只能注册一次；新增源码插件通过 import 生成器进入依赖图。
- 测试可以直接导入插件包或调用包内导出的 `RegisterForTest` 辅助，但不得绕过 `pluginkit` 另建 registry。

### 5.2 依赖注入

依赖由构造函数的 `Deps` struct 声明。字段类型定义所需接口，`json` tag 对应配置中的 `deps` 键。

```go
type RunnerDeps struct {
    Platform agentkit.Platform `json:"platform"`
    Loop     agentkit.Loop     `json:"loop"`
}

func NewRunner(cfg RunnerConfig, deps RunnerDeps) (agentkit.Runner, error) {
    return agentkit.NewRunner(cfg, deps)
}

type LoopDeps struct {
    Agents []agentkit.Agent `json:"agents"`
}

func NewLoop(cfg LoopConfig, deps LoopDeps) (agentkit.Loop, error) {
    return agentkit.NewLoop(cfg, deps)
}

type AgentDeps struct {
    SessionStore agentkit.SessionStore    `json:"sessionStore"`
    LLM          agentkit.LLMProvider     `json:"llm"`
    Tools        agentkit.ToolRuntime     `json:"tools"`
    Prompt       agentkit.PromptAssembler `json:"prompt"`
    Policies     []agentkit.Policy        `json:"policies,omitempty"`
}

func NewAgent(cfg AgentConfig, deps AgentDeps) (agentkit.Agent, error) {
    return agentkit.NewRuntime(cfg, deps)
}
```

对应配置：

```yaml
runner:
  use: runner
  config:
    shutdownTimeout: 10s
  deps:
    platform:
      use: platform/cli
    loop:
      use: loop/default
      config:
        defaultAgent: agent.coder
      deps:
        agents:
          - agent.coder

agent.coder:
  use: agent/coding
  config:
    id: coder
    model: gpt-5.5
  deps:
    sessionStore:
      use: session/store
      config:
        dir: .agent/sessions
    llm:
      use: llm/openai-compatible
      config:
        model: gpt-5.5
    tools:
      use: tools/runtime
      deps:
        tools:
          - use: tool/shell-bash
            deps:
              workspace: workspace.default
              # 交互式 ask 由 platform Permission 承载；无人值守时配 approval/auto-allow
        toolPacks:
          - use: tool/fs-workspace
            deps:
              workspace: workspace.default
        policies:
          - use: policy/deny-dangerous-shell
    prompt:
      use: prompt/assembler/default
      deps:
        sections:
          - use: prompt/section/agents-md
            deps:
              workspace: workspace.default
    workspace: workspace.default

workspace.default:
  use: workspace/default
  config:
    scope: local
```

注入规则：

- `deps` 可以引用已有实例 id，也可以内联私有插件对象。
- 内联实例未写 `id` 时，由 `pluginkit/build` 按路径生成稳定 id，例如 `runner.loop.agents[0].tools[0]`。
- `build.Build` 在 deps 阶段校验依赖类型；不实现目标接口的实例会启动失败。
- 缺失依赖、未知 kind、重复 id、配置无法 decode 都是启动错误，不是运行期回退。
- 标准 `context.Context` 只携带取消、deadline、`session_id`、`agent_id`、`tool_call_id` 等请求信息，不携带服务定位器。

### 5.3 生命周期

AgentKit 内部 Runner 图仍使用 PluginKit 的裸 `build.Build`，由 Runner root 管理其组件生命周期。外层应用启动已接入 PluginKit 的 `app.Main`/bootstrap 和真实 Runnable `main` 图，负责运行原配置管线、把同一 Result 传入 Runner.Run，并保持原独立 3 秒 Stop。外层受管作用域不会自动 Prepare/Close 内部图，也不会重复停止 Runner。AgentKit 对内部需要生命周期的组件定义可选接口，由 Runner root 统一管理。

```go
type StartStop interface {
    Start(context.Context) error
    Stop(context.Context) error
}

type AppInitializer interface {
    InitApp(context.Context) error
}
```

生命周期规则：

- 构造函数只创建对象和校验配置，不启动长期任务。
- `build.Build` 成功后，Runner 在 `Run` 中按实例图顺序调用 `AppInitializer.InitApp`（一次性准备，如复制 agents/skills、初始化 git）。
- 实现 `StartStop` 的组件按依赖顺序启动（规划中）。
- 任一组件启动失败时，已启动组件按反向顺序停止。
- `Stop` 必须有超时和错误收集，不能让一个插件阻塞全局关闭。
- 长任务必须受 `context.Context` 管理，并在 `Stop` 中停止。

### 5.3.1 插件文档（Help）

插件文档是 **kind 级** 的，不是实例级的：使用说明要在写 YAML 之前就能查到，那时还没有实例。文档写在构造函数与 Config struct 的 godoc 注释里，与 `pluginkit.Register` 同包、同文件。

约定：

- 构造函数注释以 `// NewXxx registers <kind>:` 开头，写一句话说明；`Best practices:` 段落列简短使用建议。
- Config 字段注释写语义与约束（对应 json 字段名）；字段清单本身由类型定义提供，不另维护一份。
- `pluginkit.Describe(kind)` 提供配置字段的结构化元信息，供配置工作台等程序消费。
- CLI 内置 `/plugin -l` 与 `/plugin <kind>`（`commands/registry` 贡献）；后者通过本地 `go doc` 展示对应构造函数文档（例如 `/plugin llm/openai-compatible`）。`/help plugin …` 等价于 `/plugin …`。模块发布到 pkg.go.dev 后也可直接浏览在线文档。
- `loop/default` 贡献 `/agent`、`/agent <id>` 与 `/agent use <id>`：列出已装配 agent、展示当前 session 生效 agent 与 loop 默认 agent、查看详情、为当前 session 绑定 agent；插件 kind 文档仍通过 `/plugin agent/coding` 查看。
- `subagent/inprocess` 贡献 `/subagent` 与 `/subagent <name>`：前者列出当前 workspace 默认目录（`local:agents`、`global:agents`）下的子 Agent 定义；后者展示定义详情，若名称匹配不到定义则回退到 `subagent/*` kind 的 `go doc`。

slash 命令按领域归各自插件所有：能力插件实现 `agentkit.CommandProvider` 自行贡献（`loop/default` → `/agent`、`/model`，`llm/fallback` → `/fallback`，`subagent/inprocess` → `/subagent`、`/submodel`），`commands/registry` 经 `build.WireContributions` 统一收集；不为单个命令做跨插件的定制 deps 或分派逻辑。新增模型/运行态相关的只读或可配视图时，由对应能力插件贡献自己的命令，而不是塞进 `/model`。

### 5.4 Typed Hooks

对外暴露 Agent 语义 hook，而不是通用字符串事件。hook 插件返回 `agentkit.HookProvider`，通过 `HookContribution` 显式声明贡献了哪些 hook 点；Loop 或 Agent 将它们装配进 Hook Runtime。

```go
type HookProvider interface {
    Hooks() HookContribution
}

// HookContribution 显式声明贡献的 hook 点；每个点每 provider 至多一个 handler，nil = 不挂该点。
type HookContribution struct {
    BeforeStep   BeforeStepHook
    BeforeTool   BeforeToolHook
    AfterTool    AfterToolHook
    TurnStopping TurnStoppingHook
    TurnComplete TurnCompleteHook
}

// 每个 hook 点是开放接口：可直接在 Provider 上实现，也可用 On* 包装函数。
func OnBeforeStep(h func(context.Context, *BeforeStep) error) BeforeStepHook
func OnBeforeTool(h func(context.Context, *ToolCall) error) BeforeToolHook
func OnAfterTool(h func(context.Context, *ToolResult) error) AfterToolHook
func OnTurnStopping(h func(context.Context, *TurnStopping) error) TurnStoppingHook
func OnTurnComplete(h func(context.Context, *TurnComplete) error) TurnCompleteHook
```

执行顺序：按 `deps.providers` 依赖顺序，对每个 hook 点依次拼接各 provider 的非 nil 字段。`hooks/runtime` 装配时会 slog 记录各 hook 点的最终链长。

#### 多 hook 插件共存约定

多个 hook 插件按上述顺序串成一条链，**同一 payload 指针在链上传递**，后来者能看到先来者的改写。为避免互相踩脚：

| 插件类型 | 约定 | 理由 |
|---|---|---|
| 观测/日志类（turn log、session-index） | 不返回 error；错误只 slog.Warn | 不短路别人，也不因别人报错而静默丢失观测 |
| 改写类（compaction） | 排中间；意识到顺序决定观测者看到的数据 | `BeforeStep.Messages` 是共享指针 |
| 裁决类（turn-continue） | 排靠后 | 需要看到所有改写后的最终状态；`Stop` 优先于 `Continue` |

其余规则：链上第一个 error 短路后续 hook；`TurnComplete` 应快速返回、重活放 goroutine，且插件需自行保证幂等（同一 provider 在配置图中被引用两次会执行两遍，框架不去重）。

内部 Hook Runtime 可以支持 chain、serial、parallel 三种模式；插件作者只看到稳定 payload 类型和返回约定，不调用 `next()`。hook 实例只有在 root graph 中被依赖后才会进入运行时；未配置的 hook 即使被 import 也不会运行。

`OnBeforeStep` 的 payload 携带 `Step`（turn 内 0 起的步序号，与 `step/start` 事件一致，等于本 turn 已完成步数）与 `Segment`（0 起的续跑段号，与 `turn/continue` 的 `Segment` 编号一致），hook 据此可知当前执行进度。

`OnTurnComplete` 的 payload 携带 `Steps`（本 turn 全部 segment 的步数）、`Segments`（续跑次数，单 segment turn 为 0）与 `TurnTokens`（本 turn 累计 token，未知时为 0），学习/复盘类 hook 据此判断 turn 的工作量，无需从消息历史推断。

`OnBeforeTool` / `OnAfterTool` 不是拒绝通道。允许、拒绝、询问只由 Policy Plane 产生 `Decision`，见 [5.5](#55-工具执行路径)。hook 返回的 `error` 表示插件执行失败，运行时中止该阶段并写入失败事件，它不是 Policy `deny`。

`OnTurnStopping` 是自主运行的唯一 seam：Agent 准备结束 turn 时调用它，hook 往 `Continue` 追加消息即延展一个 segment，置 `Stop` 即强制收尾。两条不变量：

| 规则 | 含义 |
|---|---|
| `Stop` 优先于 `Continue` | 任何 hook 说停就停，不看其它 hook 是否想继续 |
| 续跑消息必须落盘 | Agent 以 `turn/continue` 事件记录注入内容，derive 再把它回放成 user 消息 |

续跑策略（判断"做完没有"、续跑次数、stall）属于插件（如 `hook/turn-continue`），不属于 Agent；Agent 只负责 segment 执行并把 `Steps` / `Segments` / `Tokens` 等观测值交给 hook。步数或 token 上限如需 enforcement，由 hook 或业务在 `OnTurnStopping` 里置 `Stop` 或拒绝追加 `Continue`。

### 5.5 工具执行路径

工具运行时对**每一次** `ToolRuntime.Execute` 按固定顺序走完 Policy / hook / body。Policy Plane 是唯一 enforcement 点；typed hook 挂在这些阶段上观察或变换，不能另开拒绝通道。

`agent/coding` 配置 `toolExecution`（默认 `parallel`，对齐 pi agent-loop）：同一步内多个 `tool_calls` 时，若**任一名称**在 `ToolSpec.executionMode` 为 `sequential`（或工具实现 `ExecutionMode()` / 内建默认如 `bash`、`write`），则**整批串行**；否则在 `tools/runtime` 上**先串行 Preflight**（可见性、Policy、审批、`OnBeforeTool`），再并发执行 tool body（上限 16）。`assistant` 的 `stopReason=length` 时整批 tool 记为可恢复错误、不执行 body。`tool/call` 仍按模型顺序先落盘，`tool/result` 按同一顺序写回 Session 以便 replay。

```mermaid
flowchart TB
  Call["tool/call 已写入 Session"] --> Visible["可见性：scope 与 restriction"]
  Visible --> Policy["Policy Plane：allow / deny / ask"]
  Policy -->|deny| Denied["tool/result 拒绝，可 replay"]
  Policy -->|allow| Before["OnBeforeTool：改写 typed input"]
  Policy -->|ask| Ask["Approval.Ask"]
  Ask -->|deny| Denied
  Ask -->|allow| Before
  Before --> Around["Tool Runtime：超时、取消、并发"]
  Around --> Body["工具 body"]
  Body --> After["OnAfterTool：截断或改写模型可见结果"]
  After --> Result["tool/result 写入 Session"]
```

| 阶段 | 决策者 | 允许 | 禁止 |
|---|---|---|---|
| 可见性 | Tools Runtime + [§8](#8-作用域与可见性) | 按 scope 过滤已注册工具 | 增加工具；用 prompt 隐藏代替过滤 |
| Policy | Policy Runtime | 返回 `allow` / `deny` / `ask`；deny 写入 Session | hook `return error` 充当 deny；把其它插件的 deny 改成 allow |
| 审批 | `approval` Provider | 只处理 `ask`；决定 allow 或 deny | 跳过 Policy；审批 allow 覆盖先前的 deny |
| `OnBeforeTool` | 已装配 hook | 改写已 `allow` 的 typed 输入 | 翻转 deny；跳过 Policy；使用 `map[string]any` 作为主输入 |
| 执行 | Tool Runtime + body | 运行时实施超时与取消；body 只使用构造期注入的接口 | hook 丢弃 caller 取消；在 deny 之后仍执行 body |
| `OnAfterTool` | 已装配 hook | 截断或改写将返回给模型的文本 | 不写 Session；删除审计字段；把失败改写成未发生 |

`Decision` 使用显式种类，不用布尔值兼表示询问：

```go
type DecisionKind string

const (
    DecisionAllow DecisionKind = "allow"
    DecisionDeny  DecisionKind = "deny"
    DecisionAsk   DecisionKind = "ask"
)

type Decision struct {
    Kind   DecisionKind
    Reason string
    Audit  map[string]string
}
```

拒绝或审批拒绝若反馈给模型，必须能从 Session 日志重建。超时、取消和并发上限由 Tool Runtime 按该工具实例的 Config 实施，不把 signal 所有权交给插件。`ToolRuntime.Execute` 返回的普通 `error`（含 `Tool.Call` 入参解码失败、动态工具刷新失败等）由 **Agent 工具循环**经 `agentkit.RecoverToolExecute` 落成可 replay 的 `tool/result`，模型可据此自我纠正；仅 `agentkit.AbortTurn` 包装的错误与 `context.Canceled` 会中止当前 turn。单工具 `timeoutSeconds` 触发的超时落成 `audit.decision=timeout` 的 `tool/result`，**不**中断 turn。中止时 Agent 对当前 assistant 批次中尚未完成的 tool call 写入 `derive.InterruptedToolResult`，避免 replay 缺结果。

### 5.6 用户配置模型

MVP 配置使用两层 YAML 合并后得到 `pluginkit` root graph：

| 层 | 文件 | 说明 |
|---|---|---|
| L0 | `config.base.yaml` | 随版本发布的默认实例图；所有实例 id 以 `.default` 结尾 |
| L1 | `config.yaml` 或 `-config` 指定路径 | 用户 override；同 id 按下方规则与 L0 合并 |

合并规则（`config/loader.go` `MergeYAML` / `ResolveYAML`）：

1. **实例级**：L1 与 L0 同 id 时，若 L1 的 `use` 与 L0 不同（或 L0 无 `use` 而 L1 指定了 `use`），**整颗节点替换**；否则对 `config` / `deps` 等字段**递归深合并**。
2. **字段级**（深合并时）：标量覆盖；列表整体覆盖；`key+: [...]` 追加到 base 列表尾部；`key-: [...]` 按值从 base 列表删减（精确匹配元素）；`key: null` 删除 map 键。同一 overlay 内按「覆盖 → `+` 追加 → `-` 删减」顺序应用。
3. **实例禁用**：overlay 顶层 `instance.id: null` 表示禁用一个已有实例，loader 会自动从其他 `deps` 中清理指向它的引用，并沿用空 deps 级联裁剪。L0/base 中的顶层空实例仍是无效配置。
4. **`extends:`**（仅 YAML 层）：节点可 `extends: other.instance.id` 继承另一实例，在 `ResolveYAML` 展开后剥掉该键；需环检测。与深合并共用同一套 merge 函数。
5. **插值**（解析后的树上）：`${env:VAR}` gate 后展开为 `env:VAR`；`${var:VAR}` gate 后展开为明文；`env:VAR` 加载期不处理、运行期由 `credentials.Store` 解析（设计见 [guides/credentials.zh.md](guides/credentials.zh.md)）。另支持 `${file:相对路径}`（路径相对当前 overlay 文件所在目录）。loader 不读 `.env` 文件；`config.env` 经可注入的 `GraphEnvSource` 参与 gate。dump / 日志须脱敏 `${var:}` 展开的敏感值。
6. 以 `runner.default` 为 root，裁剪从 root 可达的顶层实例（含 inline deps 中对共享实例的引用）。
7. 输出 merged graph 后调用 `build.Build`。

详见 [config-simplification.zh.md](guides/config-simplification.zh.md)。

```yaml
# config.yaml — 只写需要覆盖的实例
workspace.default:
  use: workspace/default
  config:
    global: ~/.agentkit
    local: .agentkit
    scope: local

llm.default:
  use: llm/openai-compatible
  config:
    model: gpt-5.4
    baseUrl: https://api.openai.com/v1
    apiKeyRef: env:OPENAI_API_KEY
  deps:
    credentials: credentials.default
```

`presets/*.yaml` 也是 L1 overlay（例如 `presets/coding.yaml` 只覆盖 workspace / sessionStore 等少数实例）。

完整 L0 示例见仓库根目录 [config.base.yaml](../config.base.yaml)。AgentKit 可以在更高层提供 Preset / Feature，但它们最终必须编译成 `use/config/deps` 结构。

```yaml
runner.default:
  use: runner
  config:
    shutdownTimeout: 10s
  deps:
    platform: platform.default
    loop: loop.default

platform.default:
  use: platform/cli

loop.default:
  use: loop/default
  config:
    defaultAgent: agent.coder.default
  deps:
    agents:
      - agent.coder.default

agent.coder.default:
  use: agent/coding
  config:
    id: coder
    model: gpt-5.5
  deps:
    sessionStore: sessionStore.default
    llm: llm.default
    tools: tools.default
    prompt: prompt.default
    workspace: workspace.default

llm.default:
  use: llm/openai-compatible
  config:
    model: gpt-5.5

tools.default:
  use: tools/runtime
  deps:
    tools:
      - tool.shell-bash.default
    toolPacks:
      - tool.fs-workspace.default
    policies:
      - policy.deny-dangerous-shell.default

tool.fs-workspace.default:
  use: tool/fs-workspace
  config:
    root: work
  deps:
    workspace: workspace.default

tool.shell-bash.default:
  use: tool/shell-bash
  deps:
    workspace: workspace.default
    # 交互式 ask 由 platform Permission 承载
```

配置规则：

- 顶层 key 是实例 id；root id 通常是 `runner.default`。
- `use` 是 `pluginkit.Register` 注册的 kind。
- `config` 按 JSON 规则解码到构造函数的 Config 参数；未知字段失败。
- `deps` 的值可以是已有实例 id、内联插件对象，或它们的列表。
- 可复用实例放到顶层并通过 id 引用；私有实例优先内联在依赖处。
- `agentkit config resolve`（即 `config.ResolveFiles` / `ResolveYAML`）对 L0 + L1 overlay、`extends:` 与插值展开，输出仍是 `pluginkit` root graph。见 [config-simplification.zh.md](guides/config-simplification.zh.md)。

### 5.7 Feature 与 Preset

> **目标 API，当前未实现。** 节点级复用请先用 `extends:` + preset 链（`-config a.yaml,b.yaml`）。启动高层前端的判据见 [config-simplification.zh.md §8.2](guides/config-simplification.zh.md#82-启动判据)。

`Feature` 是可复用能力片段，适合表达“coding shell”“只读文件系统”“安全 Web”等产品能力。Feature 不执行 Go 代码，也不拥有额外生命周期。

```yaml
apiVersion: agentkit.dev/v1
kind: Feature
metadata:
  name: coding-shell

graph:
  tool.shell-bash.default:
    use: tool/shell-bash
    config:
      timeoutSeconds: 30
    deps:
      workspace: workspace.default

  approval.default:
    use: approval/auto-deny

  tools.default:
    use: tools/runtime
    deps:
      tools:
        - tool.shell-bash.default
      approval: approval.default
      policies:
        - use: policy/deny-dangerous-shell
```

Preset 选择 Feature 并声明 root Runner：

```yaml
apiVersion: agentkit.dev/v1
kind: Preset
metadata:
  name: coding
features:
  - coding-shell

graph:
  runner:
    use: runner
    deps:
      platform:
        use: platform/cli
      loop: loop.default

  loop.default:
    use: loop/default
    deps:
      agents:
        - agent.coder

  agent.coder:
    use: agent/coding
    deps:
      llm:
        use: llm/openai-compatible
        config:
          model: gpt-5.5
      sessionStore:
        use: session/store
        config:
          dir: .agent/sessions
      tools:
        use: tools/runtime
        deps:
          tools:
            - tool.shell
          toolPacks:
            - use: tool/fs-workspace
              deps:
                workspace: workspace.default
      policies:
        - use: policy/deny-dangerous-shell
```

Feature 合并规则：

- Preset 引入多个 Feature 时，后写的 Preset 字段覆盖 Feature 默认值。
- 两个 Feature 写入同一实例 id 且值不同，必须由 Preset 显式覆盖。
- Feature 只能组合配置，不能注册 Plugin Kind。
- 展开后必须生成合法 `pluginkit` root graph，再交给 `build.Build`。

用户侧简化路线（Profile、Preset、Scaffold、resolve 分阶段）见 [guides/config-simplification.zh.md](guides/config-simplification.zh.md)。

### 5.8 Resolved Graph

Resolved Graph 是 `agentkit` 高层配置展开后的结果，供 `agentkit config resolve`、测试 golden 和诊断使用。它必须可以直接传给 `build.Build`。

```yaml
runner:
  use: runner
  deps:
    platform: platform.default
    loop: loop.default

platform.default:
  use: platform/cli

loop.default:
  use: loop/default
  deps:
    agents:
      - agent.coder

agent.coder:
  use: agent/coding
  deps:
    llm: llm.default
    sessionStore: session.default
    tools: tools.default
    prompt: prompt.default
    workspace: workspace.default
    policies:
      - policy.deny-dangerous-shell

llm.default:
  use: llm/openai-compatible
  config:
    model: gpt-5.5

session.default:
  use: session/store
  config:
    dir: .agent/sessions

workspace.default:
  use: workspace/default
  config:
    scope: local

tools.default:
  use: tools/runtime
  deps:
    tools:
      - tool.shell
    toolPacks:
      - tool.fs-workspace
    policies:
      - policy.deny-dangerous-shell

tool.fs-workspace:
  use: tool/fs-workspace
  deps:
    workspace: workspace.default

tool.shell:
  use: tool/shell-bash
  deps:
    workspace: workspace.default
```

启动流程：

```mermaid
flowchart TB
  Imports["generated imports load plugin packages"] --> Register["init calls pluginkit.Register"]
  Preset["preset + features + overrides"] --> Resolve["agentkit config resolve"]
  Resolve --> Graph["pluginkit root graph"]
  Register --> Build["build.Build[agentkit.Runner](ctx, graph, \"runner\")"]
  Graph --> Build
  Build --> Start["Runner starts platform and loop"]
  Start --> Run["run turn"]
```

这种模型保留 Go 的静态 import 约束，同时把用户配置维持在“声明实例图”的层级。整行 patch、配置热 reconcile、远程配置中心可以作为后续能力，不进入 MVP。

### 5.9 多 Agent 配置

多个 Agent 不需要复制完整实例图。推荐做法是：`Preset` 定义可复用能力集合，`AgentSet` 为每个 Agent 生成独立 Agent 实例，并由同一个 Runner / Loop 管理入口与调度。

```yaml
apiVersion: agentkit.dev/v1
kind: AgentSet
metadata:
  name: local-coding-team

agents:
  coder:
    preset: coding
    workspace: .
    session:
      mode: persistent
    overrides:
      tool.shell-bash.use: tool/shell-bash

  reviewer:
    preset: readonly-review
    workspace: .
    session:
      mode: persistent
    overrides:
      tool.shell: null

  summarizer:
    preset: summarizer
    session:
      mode: ephemeral
```

配置复用规则：

- 每个 Agent 展开为独立实例 id，例如 `agent.coder`、`agent.reviewer`；Runner 仍是进程 root。
- 多个 Agent 可以共享同一 Plugin Kind，但不共享已构造实例，除非显式引入外部服务。
- Agent 级 override 只影响该 Agent 的 Resolved Graph，不修改共享 Preset。
- 临时子 Agent 使用 agent template，由父 Agent 或 workflow 在运行时生成新的 Agent 实例片段，并挂入当前 Runner / Loop 管理的执行上下文。

### 5.10 子 Agent 委派（subagent）

AgentSet 解决的是"进程里有几个平级 Agent"；子 Agent 解决的是"一个 Agent 在一个 turn 内把子任务外包出去"；`agent/chain` 解决的是"一次入站依次过多个 Agent"（声明式顺序链，节点共享 session，如路由节点切模型 → 主节点执行，见 [guides/agent-chain.zh.md](guides/agent-chain.zh.md)）。已落地 `subagent/composite`（合并 `subagent/inprocess` 与 `subagent/loop-agent`）+ `tool/subagent` + `prompt/section/subagents`。进程内子 Agent 来自工作目录 `agents/*.md`；Loop agent（如 `cursor`）在 `subagent/loop-agent` 的 `config.agents` 里声明——加一个子 Agent = 加一个文件或配置项，不改实例图。使用手册见 [guides/subagent.zh.md](guides/subagent.zh.md)。

**为什么值得做**：委派的收益是**上下文隔离**，不是并发。子 Agent 烧掉的十几轮 grep 输出留在它自己的 Session 里，回到父 Session 的只有一段结论——父 Agent 的 turn 因此不必靠 compaction 去救那些一次性的探索输出。

**子 Agent 必须有自己的 Tool Runtime**。把父 Agent 的 runtime 直接接给 Spawner 会在构造期成环：

```text
tools.default → tool.subagent.default → subagent.default → tools.default
```

`prompt` 侧同理（`prompt.default → prompt.subagents.default → subagent.default → prompt.default`）。pluginkit 在 `build` 阶段直接判 dependency cycle，所以配置里必须给子 Agent 一份兄弟实例 `tools.subagent.default` / `prompt.subagent.default`。这个约束正好和产品要求同向：兄弟实例里没挂 `tool/subagent`，"只有主 Agent 能委派"就从一条约定变成**结构性事实**——子 Agent 的可见工具列表里根本没有 `delegate`，不依赖深度计数去兜底。若配置误挂 `delegate`，`delegate` 工具按 session id 嵌套层数限制链长（最多 2 次 delegate，3 层）。

定义里的 `tools` 白名单是在那份兄弟 runtime 之上再做一层收窄的包装器：`Visible` 过滤、`Execute` 对名单外的调用返回模型可读的 deny 结果。policy / approval / hook / 超时 / 结果截断全部沿用被包装的那条执行路径（[5.5](#55-工具执行路径)），不另建一条。

**模型解析（进程内子 Agent）**：**显式配置、不做会话内隐式继承**——按「定义作者 > 显式子 Agent 配置 > wildcard > 一般默认 > 兜底」优先：`agents/<name>.md` 的 `model:` 是能力契约（与 prompt、`modalities` 一体 authored）硬排第一；其后是 `/submodel <名>` 写入的全局 `models["sub:<名>"]`，再是 `/submodel *` 写入的 wildcard `models["sub:*"]`（只影响子 Agent，specific beats general），再是父 agent 的全局 `models[<agentId>]`（`/model -g` 的一般默认，具体键压一般键）。会话级 `/model`（session bind）**不参与**子 Agent 解析——它属于主 agent 的会话语义；子 session 的 bind 同样不参与（per-delegation 临时 id 没有 `/model` 入口）。统一入口是 `sessbind.ResolveSubagentModel`，Spawner 在 child ctx 上挂 `rctx.SubagentModelScope`（父 agent id），`agent.Runtime.modelForSession` 与 telemetry（`subagent.<name>` span 的 planned model）都走它——单一解析函数保证 trace 与实际调用一致。Loop 子 Agent 不走此链，模型由定义 / 目标 Loop agent（或远端 ACP 自身）决定。

**结论的读回**：`Agent.RunTurn` 只返回 `error`，答案必须从子 Session 里取——子 Agent 调了 `tool/finish` 就用其结构化 `status` + `summary`，没调则退回最后一条 assistant 文本并标 `status=stopped`。父 Session 上只落 `subagent/start` / `subagent/end` 两条审计事件；模型看到的结论走 `delegate` 的 tool result 那一条路，"Model-visible ⟺ Logged" 不破。`subagent/loop-agent` 委派到 Loop 里已注册的 agent（如 `agent/acp-remote` 的 `cursor`）；`async: true` 时 `delegate` 立即返回 `status=running`，完成后 runner 经 `SubmitBinder` 向父 session 投递带 `[subagent-complete ...]` 前缀的 follow-up turn。`subagent/inprocess` 同样支持异步委派（`agents/*.md` frontmatter `async: true` 或工具参数覆盖），async 收尾（`subagent/end` 审计 + follow-up 投递）与 loop-agent 共用 `runtime/subagent/async.go` 的实现。

**出站可观测性**：Spawner 用 `forwardParentEmit` 包一层父 turn 的 `OutboundEmit`（来自 `ctx` 的 `KeyOutboundEmit`）：转发 `toolcall_start` / `toolcall_end` / `toolcall_delta`、限长 `thinking_delta`（单块 ≤96 rune、合计 ≤480 rune，**含将子 Agent `text_delta` 重映射为 `thinking_delta`**，供过程卡思考区展示而不进入主回复正文）、`tool/result`；原始 `text_delta` 不会作为正文 lane 转发。route 改回父 delivery session，避免主 Agent 的正文流与子 Agent 交错。飞书 / Lark 异步过程卡与同步过程区共用 `applyRichStreamEvent` 渲染上述信号。`platform/chat-api` 启用 `debugUi` 时仍主要在 `toolcall_end` 时发 SSE `tool_call`（参数完整）与 `tool_result`（正文限长 1024 rune）；`OutboundEvent.AgentID` 用于在 `/debug/` 标注 `subagent · <name>`。详见 [guides/subagent.zh.md §6](guides/subagent.zh.md#6-跑起来)。

**并发边界**：一次 `delegate` 仍只启动一个子 Agent，但同一步内多个 `delegate` tool call 可由 Agent 并行执行（各自独立 child session）。`subagent/inprocess` 同步阻塞至子 Agent 结束；`subagent/loop-agent` 支持 `async: true`，让主 turn 先结束。同一父 session 的 async job 默认不限制，可用 `maxConcurrentJobsPerSession` 限流（per-parent buffered channel）。`agent/acp-remote` 按 harness child session 持有独立 bridge，避免多 job 共享 `promptCancel`。同 session turn 顺序由 `runner` 的 per-session FIFO 保证，Loop 不再持 per-session mutex。大规模并行 fan-out 仍须考虑共享 workspace 写冲突与 `runner.maxConcurrentTurns`。

### 5.11 MCP 动态工具

MCP server 使用与 Cursor 等项目相同的 `mcpServers` JSON（默认 `.cursor/mcp.json` + `global:mcp.json`），由 `tool/mcp` 加载并作为动态工具源，经 `tools/runtime` 的 `deps.dynamicTools` 暴露给模型。`url` 支持 `http`/`https`，以及 `unix:///<socket>[:/<http-path>]`（SSE 与 streamable HTTP 共用同一套 Unix 拨号）。每次工具发现前重读配置并重连变更的 server；模型看到的是经 `tools/runtime` 清洗后的工具名（整段名仅 `A-Za-z0-9_`；与 OpenAPI/静态工具共用同一套暴露规则；重名时先注册者保留），MCP 调用仍按远端原名转发，而不是泛化 `mcp_call`。使用手册见 [guides/tools.zh.md](guides/tools.zh.md)。

## 6. Agent Spine

### 6.1 Session

Session 是 Agent 的事实源。模型请求、工具调用、工具结果、用户输入、系统注入、压缩替换都必须能由 Session 日志重建。

```go
type Session interface {
    ID() SessionID
    Append(ctx context.Context, event Event) (EventSeq, error)
    Read(ctx context.Context, from EventSeq) ([]Event, error)
    DeriveMessages(ctx context.Context) ([]Message, error)
}
```

MVP 可以使用 JSONL；生产版增加 SQLite、索引和查询 API。Session backend 也是普通 `pluginkit` 插件，例如 `session/jsonl`。

Session backend 必须守住两条不变量，否则依赖 seq 的一切（compaction 的 `beforeSeq` 截断、run-state 扫描、`Read(from)`）都会静默出错：

| 不变量 | 说明 |
|---|---|
| **seq 单调递增** | 重新打开已有 session 后，编号必须从既有最大值之上继续，不能从 1 重新开始 |
| **派生历史始终可回放** | `DeriveMessages` 经 `repairToolPairing`（对齐 pi `transformMessages` 第二遍）：`user`/新 `assistant` 前为未答 tool call 补 stand-in；跳过 `stopReason` 为 `error`/`aborted` 的 assistant；无 open round 的悬空 tool 结果丢弃。强制压缩 `dropOldest` 后剥首部 tool。`assistant/message` 落盘时写入 `ModelMessage.stopReason`（Responses `incomplete`、流错误为 `error`、step 取消为 `aborted`） |
| **落盘消息瘦身** | 与 pi `SessionManager.appendMessage` 一致：**user/assistant 正文**完整落盘；`SanitizeModelMessageForStorage` 仅去掉 inline `data:` 媒体并改为 `attachment_ref`（`Source`/`URL`），若瘦身导致体积变小则记录 `logical_chars`。`tool/call` 参数完整落盘（仅空 input 规范为 `{}`、流式残缺 JSON 换占位对象）。**tool 结果**：在工具执行侧限长（对齐 pi 工具 truncate + spill）；`PrepareToolResultForStorage` 将超长正文写入 workspace `work/tool-spill/<session>/<call>.txt`，事件内保留截断视图与 `audit.spill_path`（文案 `[Output truncated. Full output: …]` 同 pi）；无 workspace 时仅截断；spill 写入失败时同样回退为事件内截断，不因磁盘/路径问题中断 turn。`DeriveMessages` / compaction 仍对模型可见历史做二次裁剪。LLM 调用前由 `PrepareMessagesForLLM` 按 provider `modalities` 处理附件：支持 `image` 时等同 `HydrateLocalAttachments`（最近 user 的 `attachment_ref` + 当前轮 `read` 图片）；仅 `text` 时将图片/attachment 降为 `[attachment: …]` 文本，避免纯文本模型收到 vision 载荷 |

崩溃（SIGKILL / panic / 断电）会留下 `turn/start` 无 `turn/end`、tool call 无结果的日志。Agent 在每个 turn 开始前扫描并修复它，写 `session/recovery` 事件留痕；详见 [guides/autonomous-run.zh.md §6](guides/autonomous-run.zh.md#6-崩溃恢复)。

#### 6.1.1 多会话路由（IM / Slack）

单 Agent 进程可能同时服务多个对话（Slack 频道、thread、DM 等）。**每个对话单元应有独立 Session**，不能共用一个 JSONL 文件。

```go
// SessionStore 按 SessionID 打开/缓存持久化 Session
type SessionStore interface {
    Get(ctx context.Context, id SessionID) (Session, error)
}
```

**SessionID 格式**（对齐 cc-connect，由平台生成，Loop/Agent 视为不透明字符串）：

```
<platform>:<segment>[:<segment>...]
```

示例：`slack:C123ABC`、`slack:C123ABC:u:U456`、`slack:C123ABC:t:1712345678.123456`、`feishu:oc_xxx:t:om_yyy`、`chat-api:default_channel:t:conv_abc`、`cli:default`。

**RouteRef wire contract**（根包 `agentkit.RouteRef`）：

```go
type RouteRef struct {
    Instance string `json:"instance,omitempty"` // 具体适配器；缺省回退 Platform
    Platform string          // 投递平台 id
    Kind     RouteKind       // payload 类型，如 "session"
    Target   json.RawMessage // 由 kind 对应 codec 解码
}
```

`Platform` 表示协议类型，`Instance` 表示具体适配器。multiplex 以 `DestinationID()` 选择实例，逻辑会话、租户和绑定键使用实例命名空间；原始平台 delivery ID 不变。事件路由上下文只保存在 `MessageEvent.Envelope`，出站不再重复保存 PlatformID。

核心层（Runner / Loop / Agent / tools）只存储或复制 `RouteRef`，不解析 `Target`。`runtime/rctx` 是 `RouteKindSession` 的 codec owner：`BuildSessionRoute` 构造、`DecodeSessionRoute` / `RouteSessionID` 解码 delivery id。JSON 读取兼容 legacy `session` 嵌套字段、flat `sessionId/channelId/...` 与旧 `data` 编码；写出统一使用 `target`。

**结构化字段不变量**：`RouteRef` 是绑定解析（`BindKeys` / `sessbind`）的**唯一真源**，而不是各个消费者自己去解析 delivery id。为此 `SessionRouteTarget` 的 `ChannelID` / `ThreadID` / `ScopeUserID` 在**每条路径**都被补齐：`BuildSessionRoute` 在构造时从 delivery id 回填缺失字段（各 producer——IM、CLI、schedule、headless——只需给出自己知道的部分，例如 `WithDeliverySession` 只给 delivery id），`DecodeSessionRoute` 在解码时对裸字符串 target、legacy flat JSON（结构化字段出现前持久化的 job/事件）同样回填。因此消费端只需读结构化字段，永不重复解析字符串。反过来，`ParseDelivery` 仍是「字符串 → 组件」的底层原语，供**手上只有裸字符串**的场景使用（`ReconstructReplyCtx`、`workspace_key`、旧持久化数据的读取边界等）——这两者不是替代关系：`RouteRef` 是已解析的路由，`ParseDelivery` 是把字符串变成组件。

路由约定：

| 组件 | 职责 |
|------|------|
| **Platform**（如 `platform/slack`） | 从 IM 事件生成稳定 `Envelope.Route`（delivery）；出站 `OutboundEvent.Route` 原路返回，由 `Send` 解析投递目标 |
| **Loop** | 按 `TurnEnvelope.Conversation` 串行调度；不调用 `SessionStore` |
| **Agent** | `RunTurn` 从 `session.SessionIDFromContext` 读取 conversation，并通过 `deps.sessionStore.Get` 加载 Session |
| **`session/store`** | 按不透明 SessionID 懒加载 `{safe_id}.jsonl`；进程内 LRU 缓存最近活跃的 session；内存只保留 compaction 标记 + 最近 `maxLoadedEvents` 条事件，压缩后裁剪已折叠历史；完整审计读盘 |
| **`session/sql`** | 与 `session/store` 相同的 Session / ActiveSession / runtime 语义，事件与 sidecar 写入 SQL（PostgreSQL 或 SQLite 等 `database/sql` 后端）；**不**在 workspace 写 JSONL |

所有入口（含 CLI）必须在 `MessageEvent.Envelope.Route` 上设置 delivery。CLI 使用稳定 delivery `cli:default`，Runner 经 `session/store` 的 active-session 映射（`sessions/<stable>/current.json`）解析当前 conversation；`/new` 创建新 logical session 并更新该映射。配置示例：

```yaml
loop:
  use: loop/default
  deps:
    agents:
      - agent.coder

session.store:
  use: session/store
  config:
    dir: .agent/sessions
    maxCachedSessions: 64   # 0 = 不限制
    cacheIdleTTL: 30m       # 可选；空闲超过该时长从内存淘汰
    maxLoadedEvents: 256    # 0 = 全量加载；有 compaction 时自动跳过已折叠历史

agent.coder:
  use: agent/coding
  deps:
    sessionStore: session.store
    llm: llm
    tools: tools
```

**PostgreSQL 会话库**（不落 workspace JSONL）：

```yaml
sessionStore.default:
  use: session/postgres
  config:
    dsn: postgres://user:pass@db.example.com:5432/agentkit?sslmode=require
    maxCachedSessions: 64
    cacheIdleTTL: 30m
    maxLoadedEvents: 256

# 检索索引与会话同库：从 ak_session_events 增量派生，替代扫 JSONL 的 session/sqlite-index。
sessionIndex.default:
  use: session/sql-index
  config:
    driver: pgx
    dsn: postgres://user:pass@db.example.com:5432/agentkit?sslmode=require

agent.coder:
  use: agent/coding
  deps:
    sessionStore: sessionStore.default
```

> 使用 `session/sql` / `session/postgres` 时，应把 `session/sqlite-index` 换成 `session/sql-index`（索引与会话同库同 DSN，Docker 只需持久化一个卷/一个 PG）；继续用 `session/sqlite-index` 会扫 workspace 下不存在的 `sessions/*.jsonl`，检索结果为空。

```mermaid
flowchart LR
  Slack["platform/slack"] -->|"Envelope.Route"| Loop
  Loop -->|"SessionIDFromContext"| Agent
  Agent -->|"SessionStore.Get"| Store["session/store"]
  Store --> F1["C001.jsonl"]
  Store --> F2["C002.jsonl"]
```


进程内上下文键由 `agentkit` 根包定义，插件直接读取，不再提供 `WithTurn` / `TurnFrom` 包装层：

```go
session.SessionIDFromContext(ctx)   // TurnEnvelope.Conversation
session.PlatformFromContext(ctx)
session.UserIDFromContext(ctx)
session.AgentIDFromContext(ctx)
ctx.Value(agentkit.KeyTurnID)
ctx.Value(agentkit.KeyToolCallID)
```

这些 key 只承载请求标识，不承载 `Session`、`SessionStore`、LLM、ToolRuntime 等服务对象。

### 6.2 Runner

```go
type Runner interface {
    Run(context.Context) error
    Stop(context.Context) error
}
```

Runner 是 `pluginkit` root plugin 的返回值，负责连接 Platform 和 Loop，管理生命周期、取消、优雅退出和后台错误收集。Runner 不直接调用 LLM 或 Tools，也不持有具体业务策略；这些由 Loop 下方的 Agent 处理。

**并发分发**（`config.maxConcurrentTurns`，默认 1）：

| 保证 | 实现 |
|---|---|
| 同一 session 内严格保序 | 每个 session 一个 worker 顺序消费自己的队列。Loop 虽然也按 session 加锁，但用的是普通 mutex，而 Go 的 mutex 不保证 FIFO，所以顺序必须在调度层显式保证，不能依赖锁 |
| 并发上限可控 | slot 信号量；**每个请求携带且仅携带一个 slot**，dispatch 结束后归还。入队请求不需要再抢 slot，因此不会死锁 |
| 读取不超前 | 入队前先取 slot，所以 `in-flight + queued ≤ maxConcurrentTurns`；等于 1 时行为与全串行完全一致（不会提前读走下一条事件） |
| 单个 turn 崩溃隔离 | 每个 turn 包一层 recover，panic 记堆栈 + 报到该 session 的 error 通道后继续服务 |
| 关停不截断 turn | 退出前等待进行中的 turn 落盘 `turn/end`，上限 `shutdownTimeoutSeconds` |
| 插件后台工作可取消 | 实现 `agentkit.ShutdownHookProvider` 的插件（如 `hook/background-review`）经 build 图贡献关停钩子，Runner 在退出时调用，无需 import 具体插件 |

默认 1（串行）是有意的：不同 session 的 turn **共享同一个工作区**，两个 agent 并发跑 `go build` 或改同一个文件是真实风险。会话之间真正独立的传输（IM、HTTP）才该往上调。

由此 `Platform.Send` 必须支持并发调用（每个 turn 从自己的 goroutine 发出），`Receive` 仍只由单个 goroutine 调用。

**入站前缀**（对齐 cc-connect）：Runner 在 `handleInbound` 前按 `runner.config.inject` prepend `[meta sender_id=... timestamp="..." task_id="..." ...]`，写入 session 后 derive 原样回放。详见 [multi-tenant.zh.md](guides/multi-tenant.zh.md#2-识别不同用户)。

### 6.3 Platform

```go
type Platform interface {
    Receive(context.Context) (MessageEvent, error)
    Send(context.Context, OutboundEvent) error
}
```

Platform 是消息入口适配层。CLI、HTTP、SDK、IM、Worker 都可以是不同 Platform 插件。它只负责把外部输入转成 `MessageEvent`（入站时设置 `Envelope.Route` 作为 delivery 回邮地址；`Conversation` / `Workspace` 由 Runner 在 dispatch 前填充），以及把 Runner / Loop 产生的输出写回外部系统，不负责 Agent 决策、工具执行或模型调用。各 `platform/*` 插件拥有 delivery id 生成规则；Loop 与 Agent 不解析 route target 段。

多个 Platform 可在同一 Agent 中共存：用 `platform/multiplex` 聚合各入口，Runner 仍只依赖一个 `Platform`。入站消息携带 `PlatformID`，出站事件必须携带 `PlatformID` 并路由回对应 leaf 通道；`multiplex` 不接受空 `PlatformID`，不会向所有子平台广播。

Assistant 流式输出对齐 Pi RPC，经 `OutboundEmit` 在 turn 执行期间即时 `Send`：

| OutboundEvent.Type | 含义 |
|---|---|
| `message/start` | assistant 流开始，携带初始 message |
| `message/update` | 增量更新，`data.assistantMessageEvent.type` 为 `text_delta` / `thinking_delta` / `toolcall_delta` / `toolcall_end` 等 |
| `message/end` | assistant 消息定稿（session 在此时持久化） |
| `tool/result` | 单条工具执行完成，携带落盘后的 `ToolResult`（超长正文已 spill 时含截断视图与 `audit.spill_path`）；Agent 在 `AppendToolResult` 之后发出，供 Platform 实时展示；**同时**经 `DeriveMessages` 回放为 `tool` 角色消息（与 session 事件一致） |

`message/update` 的 wire payload 不包含 cumulative partial，只携带 delta 与 `contentIndex`，与 Pi `toJsonEvent()` 一致。

`platform/chat-api` 在 `debugUi: true` 时把上述出站事件映射为 SSE：`text_delta` / `thinking_delta` → `text_delta`；`toolcall_end` → `tool_call`（含完整 `input`，不在 `toolcall_start` 时提前发）；`tool/result` → `tool_result`（正文限长 1024 rune）。子 Agent 经 [§5.10](#510-子-agent-委派subagent) 的 `forwardParentEmit` 转发的工具事件走同一路径，`agent_id` 区分来源。交互细节见 [guides/platform-interaction.zh.md](guides/platform-interaction.zh.md)。

**飞书附件缓冲（pending attachments）**：飞书把文件、图片、语音、视频作为独立消息发送，用户「先发文件、再发文字」时文件和文字会落到不同 user turn。`platform/feishu` 在内存中按 sessionKey 维护 `pendingAttachments` 缓冲区：附件消息到达后立即落盘到 `upload/`，只把 workspace 路径与元数据（mime/size/origName/image）记入缓冲，**不 dispatch**；后续 `text` / `post` / `merge_forward` 消息到达时 `drainPendingAttachments` 取出缓冲附件，通过 `InboundOpts.PresavedAttachments` 合并进同一条 `MessageEvent`，使 agent 在同一轮看到文字与文件。缓冲条目带 3 分钟 TTL timer（`pendingTTL`，默认 `defaultPendingAttachTTL`），超时静默清除；`Stop` 时 `flushPendingAttachments` 停掉所有 timer。群聊话题（`threadIsolation`）内，一旦某 thread 被 @bot 触发过（`activeThreadSessions`），后续纯附件消息可免 @ 直接进缓冲；默认纯文字仍需 @ 以避免无关 chatter 灌入，开启 `threadNoMention` 后话题内所有消息（含纯文字）均可免 @，实现「群默认 @、话题内免 @」的分层触发语义。

### 6.4 Agent

```go
type Agent interface {
    ID() AgentID
    RunTurn(ctx context.Context, input TurnInput) error
}
```

- **context key**：Loop 在 `Dispatch` 时把 `TurnEnvelope`（含 conversation、delivery route、workspace、actor）、`AgentID` 以及 per-session `Control` 写入 `ctx`；`workspace` 插件从 envelope 推导租户目录，Agent 读写历史使用 `SessionIDFromContext`。下游插件通过 deps 注入 `workspace.Service`，调用 `Resolve(ctx, rel)` 解析相对配置路径。
- **Active Session**：Slack / 飞书等 IM 以及 chat-api 的 delivery key 是固定投递地址，`/new` 不改变它，而是在 `session/store` 里记录 `sessions/<stable>/current.json`，把 stable delivery/effective key 指向新的 SessionID；没有映射时 SessionID 默认等于 runner 折叠后的 effective id，chat-api 的 stable key 由 `conversation_id` 组成。
- **Agent 路由**：Runner 在解析 SessionID 后统一解析 agent，再交给 Loop。优先级为 session `runtime.json` 的 `agentId`（`/agent use`）→ channel active entry 的 `agentId`（`/agent -c use`；`local:runtime.json` 仅作遗留只读回退）→ `global:runtime.json`（`/agent -g use`）→ `MessageEvent.Envelope.AgentID`（请求显式指定）→ `loop.defaultAgent`。平台 slash 用 `runnerSessionScope`（与 `runner.config.sessionScope` 对齐）解析 entry key。
- **会话模型**：`agent/coding` 发起 LLM 前按 **会话 `runtime.json` 的 `model` → 全局 `global:runtime.json` 的 `models[<agentId>]` → agent 配置 `model`** 解析；`/model`、 `/model -g` 写入同一 overlay 文件。进程内子 Agent 例外：只走「md `model:` → `models["sub:<名>"]`（`/submodel <名>`）→ wildcard `models["sub:*"]`（`/submodel *`）→ 父 agent global」的显式链，会话 bind 不参与（见 [5.10](#510-子-agent-委派subagent)）。
- **TurnInput**：只携带本次 turn 的业务载荷（`Message`、`Emit`），不重复携带 SessionID / AgentID / Control。
- **Loop.Steer/FollowUp**：从 `TurnEnvelope.Conversation`（`session.SessionIDFromContext`）路由到 Loop 侧 per-session `Control` 队列；`Dispatch` 时把同一 `Control` 写入 `KeySessionControl`。Steer 对齐 Pi：入队后不 `cancelStep`，Agent 在当前 step（LLM + 工具）自然结束后、下次 LLM 调用前 `PopSteering` 注入；Runner 在 session busy 时将入站消息路由到 `Steer` 而非开新 turn。若 steering 在 segment 已决定结束、turn 尚未完全退出时到达，Agent 会再跑一个 segment 消化；`Dispatch` 在 follow-up 循环里也会 drain 残留的 steering，避免消息丢失。
- **FollowUp**：写入 followUps 队列；由 `Loop.Dispatch` 在 turn 结束后按 `followUpMode`（`one-at-a-time` / `all`）继续调度。
- **Cancel**：设置取消原因并打断当前 step；与 steer 不同，会终止整个 turn。

### 6.5 Agent Loop

Loop 消费 Platform 进入 Runner 的消息事件，选择目标 Agent，并驱动完整 Turn / Step。默认实现应覆盖单 Agent 和多 Agent 的调度路径。

```mermaid
sequenceDiagram
  participant User
  participant Platform
  participant Runner
  participant Loop
  participant Agent
  participant Session
  participant Prompt
  participant LLM
  participant Tools

  User->>Platform: inbound message
  Platform->>Runner: MessageEvent
  Runner->>Loop: Dispatch
  Loop->>Agent: RunTurn
  Agent->>Session: turn/start
  Loop->>Loop: OnBeforeStep
  Agent->>Session: step/start + user/message
  Agent->>Prompt: BuildPrompt
  Agent->>LLM: Stream
  LLM-->>Agent: assistant deltas
  Agent->>Platform: message/start + message/update*
  Agent->>Session: assistant/message
  Agent->>Tools: execute calls
  Tools-->>Session: tool/call + tool/result
  Agent->>Platform: tool/result*
  Agent->>Session: step/end
  Agent->>Agent: OnTurnStopping
  Agent->>Session: turn/continue（若续跑，回到 step/start）
  Agent->>Session: turn/end
  Agent->>Platform: message/end
```

Loop 不直接依赖具体工具、模型、压缩器、审批器或沙箱。它只调用 Agent 接口、调度策略和已装配的 loop-level hooks。

一个 turn 由一个或多个 **segment** 组成：segment 内工具循环在模型停调工具前持续；整 turn 的模型步数由 `agent/coding` 的 `maxSteps`（默认 200）硬顶。段末由 `OnTurnStopping` 决定收尾还是续跑；默认主 agent 不挂 turn-stopping 续跑 hook。`hook/turn-continue` 的 `maxContinuations` 控制单 turn 最多续跑几次；为 0 时不注入 `Continue`。

### 6.6 Prompt

Prompt 组装器管理多个 section：

```go
type Section struct {
    Name  string
    Build func(context.Context, PromptRequest) (PromptSection, error)
}
```

`prompt/assembler/default` 按 `deps.sections` 列表顺序组装，不再使用显式 `order` 字段。`PromptRequest` 只携带历史 `Messages`；工具 schema 由 Agent 直接传给 LLM，不经过 Prompt 组装器。`PromptAssembler.Assemble` 直接返回 `[]ModelMessage`（section 在组装时合并进 leading system message）。

插件可以作为 `prompt/section/*` 返回 Section 或 SectionProvider。Prompt 组装结果必须能追溯到 Session 日志和当前配置；临时运行态信息如果进入模型，也需要对应事件或可重建来源。

### 6.7 Tools

工具运行时负责：

- 工具注册和同名冲突检查。
- JSON Schema 生成与校验。
- scoped 工具可见性。
- 审批、超时、并发、结果截断和审计事件；顺序与禁止项见 [5.5](#55-工具执行路径)。
- 工具结果写入 Session。

```go
type Tool interface {
    Name() string
    Description() string
    InputSchema() JSONSchema
    Call(context.Context, json.RawMessage) (string, error)
}
type ToolResult struct {
    ID      ToolCallID
    Name    string
    Content string
    Audit   map[string]string // runtime-only
}
```

工具作者仍使用泛型输入输出；`agentkit.NewTool` 负责把 typed handler 包装为运行时接口。handler 返回 `string` 时直接作为 tool result；其他 Go 值 JSON 化为文本；handler 的 `error` 返回值会转为模型可见的错误文本。`Tool.Call` 在入参解码等阶段失败时向 Execute 返回 `error`，由 Agent 侧 `RecoverToolExecute` 写入 `tool/result`（`audit.decision=error`）。Policy 评估失败、审批通道失败、以及 `OnBeforeTool`/`OnAfterTool` hook 失败应使用 `agentkit.AbortTurn` 返回。Tool Runtime 补上 `ID`/`Name` 及可选 `Audit` 后写入 Session。Policy `Decision.Audit` 在 deny 时会合并进 `ToolResult.Audit`。

### 6.8 LLM

```go
type LLMProvider interface {
    Stream(ctx context.Context, req Request) (Stream, error)
}
```

LLM Runtime 负责：

- **Provider / 协议选择**：推荐 `deps.llm` 接 `llm/router`，由多个协议实例（`llm/openai-chat`、`llm/openai-responses`、`llm/anthropic` 等）各自声明 `config.models[].id`；Agent 只设 `config.model`，router 精确匹配模型 id，未命中则委托 `deps.default` 协议实例（模型名不改写）。设计见 [LLM 协议路由](../plans/2026-09-23-llm-protocol-router-design.md)。单协议部署可继续直接使用 `llm/openai-compatible`。
- **`modalities` 声明**：协议实例在 `config.models[].modalities` 或实例级 `config.modalities` 声明输入能力；router 实现 `ModelModalityAwareLLM` 时 Agent 按**当前 model** 查询。未配置时默认 text+image。Agent 在 `PrepareMessagesForLLM` 中按 modalities 决定是否 hydrate 图片；hydrate 从 workspace 读取图片（读取上限 10MB），优先经 `runtime/media.FitForVision` 压到默认 ≤1MB / 长边 2048px 后注入 `image_url`；失败则原样转发。token-limit 估算对 inline `data:` 视觉载荷使用占位字符数，与落盘 `logical_chars` 一致。
- 请求构造和 hook。
- 流式 chunk 归一化。
- 使用量统计。
- provider 错误分类和可重试策略（含 OpenAI 兼容流 SSE chunk JSON 截断，如 `unexpected end of JSON input`；Agent 默认 `retry.enabled` 下按 step 自动重试，Session 仅在 step 成功后才 append assistant 消息）。
- **空 completion 检测与重试**：模型流正常结束（EOF）但产出为零价值时（无 tool call、无可见文本/媒体、或 `output_tokens=0`），`runStep` 将其识别为 `ErrEmptyCompletion` 并走 step retry；重试耗尽后 turn 以错误结束（不再静默 `no-tool-calls`）。仅 thinking 无正文的 completion 仍视为空。空 completion 的 assistant 不落盘（`assistantMessageWorthPersisting` 为空时跳过），审计依赖 WARN 日志。`AssistantStopReasonEmpty = "empty"` 保留给需要持久化标记的场景。

## 7. 能力扩展模型

**默认规则：一个模型可见功能就是一个具体 tool 插件**，配置直接写在该插件的 `config` 里，不再为了形态统一拆成 provider + consumer 两段接线。

```text
plugins/tool/
  fs/           # tool/fs-workspace, tool/fs-memory
  shell/        # tool/shell-bash
  web/          # tool/web-fetch-http, tool/web-search-tavily, tool/web-search-exa, ...
  mcp/          # tool/mcp
  subagent/     # tool/subagent
  todo/         # tool/todo
  finish/       # tool/finish
  ...
```

只有真正跨多个插件共享、且不适合内聚进单个 tool 的能力才保留独立插件：

| 插件 | 何时保留 |
|---|---|
| `workspace/default` | 多插件共享根路径解析 |
| `credentials/env` | LLM / Exa 等共用 key 解析 |
| `session/store` | todo / finish / skill 写 Session |
| `approval/*` | Policy Plane 的 ask 出口 |
| `schedule/file` | worker cron 与 tool/schedule 共用 registry |
| `skill/filesystem` | skill 发现与加载 |

常用 tool 插件：

| 插件 kind | 模型工具名 | 说明 |
|---|---|---|
| `tool/fs-workspace` | `read` / `write` / `edit` / `grep` / `find` / `ls` | 模型面文件工具组；IO 走 `deps.fs`。`filesystem/local` 下 `grep`/`find` 尊重 `.gitignore`；详见 [plugin-catalog.zh.md](plugin-catalog.zh.md) |
| `tool/fs-memory` | 同上 | 内存 FS，测试与冒烟 |
| `tool/shell-bash` | `bash` | bash 执行（入参/描述/合并输出与 pi coding-agent 对齐：`command`、可选 `timeout`、尾截断 2000 行/50KB + spill）；L0 默认 `deps.credentials.integrations`，见 [guides/credentials.zh.md](guides/credentials.zh.md) |
| `tool/web-fetch-http` | `web_fetch` | HTTP 抓取，无需凭据 |
| `tool/web-search-tavily` | `web_search` | Tavily 搜索（L0 默认），缺 key 不阻断构造 |
| `tool/web-search-exa` | `web_search` | Exa 搜索（可选替代） |
| `tool/web-fetch-scripted` / `tool/web-search-scripted` | 同上 | 无网络替身 |
| `tool/skill` | `skill` | 按名加载 `SKILL.md` 注入会话。附属文件用 `read`，脚本用 `bash`。依赖 `skills` + `sessionStore` |
| `tool/subagent` | `delegate` | 子 agent 委派 |
| `tool/ask-user` | `ask_user` | HIL 提问 |

`tools/runtime` 按工具来源分开挂载：`deps.tools` 接收单个 `agentkit.Tool`，`deps.toolPacks` 接收 `agentkit.ToolPack`（一个插件实例暴露多个模型工具），`deps.dynamicTools` 接收运行时动态发现的 `agentkit.ToolProvider`。聚合后可通过 `config.allowTools` / `config.denyTools` 按模型可见工具名再做统一 restriction（与 MCP/OpenAPI 来源侧过滤可叠加）。

`cap/*` 保留真正可替换的能力接口（如 `workspace.Service`、`filesystem.Service`、`compaction.Service`、`telemetry.Exporter`）。`filesystem/local` 是本地盘标准实现（`.gitignore` 在 `runtime/filesystem`）；S3 / 远程等另注册 `filesystem/<name>`。Tool 内聚模型面，字节 IO 经 deps 注入。

设计规则：

- 优先单插件完成模型可见功能；出现多个真实实现或多个消费者时再拆分。
- 只有 workspace、filesystem、credentials、session、approval 等运行时共享能力继续作为 deps 注入。
- 安全策略挂在执行路径上（Policy Plane + provider 内硬约束），不能只靠 prompt 隐藏工具。

### 7.1 Policy Plane

安全策略不应分散在 shell、fs、web、subagent 各自实现里。平台提供统一的 Policy Plane；高风险能力在 body 之前走 [5.5](#55-工具执行路径) 的同一组判定。工具是否出现在模型可见列表由 scope 与 restriction 决定，不由 Policy 增删工具。

Policy Plane 判定已可见调用以及能力操作：

- 调用是 `allow`、`deny` 还是 `ask`。
- 文件路径是否可读写。
- 命令是否允许执行。
- 网络访问是否允许。
- 凭据引用是否可解析。
- 子 Agent 是否允许启动。

策略插件返回 `agentkit.Policy`，由 Agent 注入统一 Policy Runtime。拒绝与审批拒绝必须写入 Session 或审计日志；反馈给模型的内容必须可从 Session 重建。

## 8. 作用域与可见性

作用域解决“同一进程内多个 Agent 能力不同”的问题。由于能力由构造期 deps 固定，作用域只影响模型可见组件和运行时 restriction，不在请求路径重新解析 Provider。

| 作用域 | 可见范围 | 用途 |
|---|---|---|
| global | 当前 root graph 的基础组件 | 默认工具、默认 provider |
| preset | 使用该 preset 的 Agent | coding、安全模式、只读模式 |
| agent | 单个 Agent | 临时工具、子任务 persona、一次性限制 |
| turn | 当前 Turn | 注入上下文、临时策略 |

规则：

- 更小作用域可以 shadow 同名工具，但不能替换构造期注入的能力接口。
- restriction 只减少可见工具集，不增加工具。
- scoped 注册必须绑定生命周期，Agent 结束后自动释放。
- 若要换一套能力实例，创建另一个 Agent 实例或 Runner root graph，或在构造期注入包装后的接口。

### 8.1 Workspace 路径

`workspace/default` 定义 **global**（默认 `~/.agentkit`）与 **local**（默认 `<cwd>/.agentkit`）两个根，通过 `scope` 选择默认根（L0 默认 `global`）。

需要解析相对路径的插件（`tool/fs-workspace`、`tool/shell-bash`、`session/store`、`skill/filesystem` 等）调用 `workspace.Resolve(ctx, rel)`：

| 写法 | 含义 |
|---|---|
| `sessions` | 相对当前 `scope` 默认根 |
| `global:skills` | `~/.agentkit/skills` |
| `local:../skills` | `<cwd>/skills`（项目根，随仓库提交） |
| `local:skills` | `<cwd>/.agentkit/skills`（运行时/租户私有覆盖） |
| `..` | 项目根（`workspace/default`）；`workspace/tenant` 禁止 `..` |
| `~/foo` | 绝对路径 |

**配置层 vs 运行时 / 模型面**

- `local:` / `global:` **只出现在配置**（preset、YAML、插件 `config` 字段）。装配/初始化或每次 `workspace.Resolve` / `runtime/workspace.ResolveFile` 之后，运行态与模型面一律使用**宿主机绝对路径**；业务代码、工具回显、telemetry、session 派生历史不得再出现 `global:`/`local:`（`cap/workspace.IsScoped` 可检测泄漏）。
- **Session、入站附件、工具回显、LLM 历史、skill 资源根目录**对模型一律为 **宿主机绝对路径**（`runtime/media.AgentLLMPath`）；`local:`/`global:` 仅存在于配置与插件内部，不出现在模型可见文本中。工具入参仍接受 work 下相对路径（解析后与绝对路径等价）；**bash / 脚本执行**在绝对 cwd 与绝对路径上操作。
- **持久化索引**（如 `api.json` 的 `apis.*.path`）在 `/openapi add` 写入时经 `workspace` 解析为绝对路径；`filesystem.local.state` 开启 `unrestricted` 以便读取 global 与 local 两侧的绝对 spec 路径。
- `tool/fs-workspace` 的 `root` 仍为 `work`；模型与工具回显使用相对该根的 `upload/foo` 等形式（`work/` 前缀仅存在于租户磁盘布局，不出现在模型可见文本中）。

| 场景 | fs 根 / shell cwd | 说明 |
|---|---|---|
| L0 默认 | `work` / `work` | fs 默认 `unrestricted: true`：工具路径不解析 `global:`/`local:`，用绝对或相对 fs `root`（含 `..`）；插件 `config.root` 仍可用作用域前缀 |
| `presets/coding.yaml` | `work` / `work` | 与 L0 相同；local 根为 `<cwd>/.agentkit/` |
| `presets/multi-tenant.yaml` | `work` / `work` | 与 L0 相同；租户隔离靠 local 根分目录，fs 默认可跨根读 global skill 等资源 |

```yaml
# 典型绑定（L0 默认，多数 preset 无需覆盖）
workspace.default:
  use: workspace/default
  config:
    scope: local

tool.fs-workspace.default:
  use: tool/fs-workspace
  config:
    root: work
    unrestricted: true
  deps:
    workspace: workspace.default

# 需要把 fs 限制在 root 内时，单独建实例并设 unrestricted: false
tool.fs-workspace.restricted:
  use: tool/fs-workspace
  config:
    root: work
    unrestricted: false
  deps:
    workspace: workspace.default
```

Skills 目录叠加示例：`dirs: [local:../skills, local:skills, global:skills]`，先命中者优先。

`skill/filesystem` 按 [Agent Skills 规范](https://agentskills.io/specification) 发现 bundle：`skills/<name>/SKILL.md`，并校验 frontmatter：

| 字段 | 规则 |
|---|---|
| `name` | 必填，kebab-case，≤64 字符，**必须与父目录名一致** |
| `description` | 必填，非空，≤1024 字符 |
| `license` / `compatibility` / `metadata` / `allowed-tools` | 可选；`compatibility` ≤500 字符；`metadata` 为 string→string |
| 正文 | frontmatter 之后的 Markdown，加载时注入模型 |

扩展字段（非 Agent Skills 标准，来自 deepseek-harness）：`whenToUse`、`disable-model-invocation`、`user-invocable`。根目录下的 flat `*.md` 不会被当作 skill；不合规 bundle 会 `slog.Warn` 并跳过。

多租户路径语义见 [guides/multi-tenant.zh.md](guides/multi-tenant.zh.md)。

## 9. 插件发现与开发工作流

Go 无法运行时扫描 `.go` 文件并执行新包的 `init()`，本设计也永远不解释 Go 源码。平台通过 import 生成器提供接近“放目录即启用”的体验。

```text
agentkit/
├── cmd/agent/main.go
├── config.base.yaml        # L0 默认实例图
├── runtime/                # Runner、Loop、Platform、Agent 等核心实现
│   ├── rctx/               # 运行时上下文协议：ctx 读写器、路由 codec、workspace 键名（仅依赖根包）
│   ├── session/derive/     # 事件 → 模型消息投影（sanitize/hydrate/prune/spill）
│   ├── session/sessstore/  # JSONL/memory/static、sidecar、命令插件；session/sql 实现（不含驱动）
│   │   ├── sqlite/         # session/sqlite，单独链入 modernc.org/sqlite
│   │   └── postgres/       # session/postgres，单独链入 pgx
│   ├── session/sessbind/   # agent/model 绑定与 active-session 解析（操作 SessionStore 接口）
│   ├── session/sessevents/ # 会话事件追加与运行状态查询（Append*/RunState/恢复，纯函数）
│   ├── session/sessindex/  # session/sqlite-index：会话 FTS 索引（仅 SQLite）
│   │   └── sqlindex/       # session/sql-index：同库 FTS（pgx + SQLite）
│   └── command/            # slash 命令注册表（收集/过滤/分发；命令由各插件自贡献）

跨包纯函数边界（避免 import 链带入插件注册）：

| 纯函数 | 位置 | 为什么不在实现包 |
|---|---|---|
| step-limit 错误判定与用户文案（`isStepLimitError` / `stepLimitUserMessage`） | 各自包内（`runtime/agent/maxsteps.go` + `runtime/loop/steplimit.go`） | 逻辑极简单（错误串匹配 + 固定文案），不抽共享包；loop 用 `err.Error() == string(StopStepLimit)` 判定，不再 import `runtime/agent`（及其 `llm/*`、`compaction/*`） |
| schedule fire 元数据（`IsFireTurn` / `IsFireStateless`） | `cap/schedule` | loop/runner 只读元数据；放 cap 后不再 import `runtime/schedule`（`schedule/engine` 注册） |
| delivery 路由（`ResolveRoute` / `NormalizeSessionID` / `OutboundRoute`） | `runtime/rctx` | 平台/工具解析路由；rctx 是所有 runtime 层的公共依赖且只依赖根包+cap 类型，放这里后 `runtime/platform/common` 不再 import `runtime/delivery`（`delivery/assistant` 注册）；`cap/delivery` 只保留 `Route`/`RouteInput`/`Sender`/`Assistant` 类型 |

实现包（`runtime/schedule`、`runtime/delivery`）保留同名 deprecated wrapper，旧 import 路径继续可用。
├── cap/                    # 可替换能力接口与 DTO（workspace、compaction、telemetry…）
├── plugins/                # 工具、Hook、Policy、Prompt、learning 等插件
│   ├── tool/fs/            # tool/fs-workspace、tool/fs-memory
│   ├── tool/               # shell、web、mcp、send…
│   └── compaction/         # summary、prune-tool-results、pipeline
├── presets/                # L1 overlay
└── scripts/
    ├── gen-imports/
    └── check-plugin-imports/   # 禁止 plugins/* 互相 import
```

生成文件：

```go
package all

import (
    _ "github.com/lengzhao/agentkit/plugins/fs"
    _ "github.com/lengzhao/agentkit/plugins/tool/fs"
    _ "github.com/lengzhao/agentkit/plugins/tool/mcp"
    _ "github.com/lengzhao/agentkit/plugins/compaction"
)
```

开发命令：

```sh
go generate ./...
go run ./cmd/agent --preset coding "inspect this repo"
```

开发态 watcher：

```text
*.go / *.yaml 变更 → go generate ./... → 停止旧进程 → go run ./cmd/agent
```

这不是进程内 HMR，但符合 Go 工具链，也能保持插件状态和生命周期语义简单。

## 10. 可观测性与诊断

易扩展的平台必须能解释“为什么插件没有生效”。诊断命令分为两层：`agentkit` 解释高层配置如何展开，`pluginkit/build` 错误解释实例图构造失败在哪个阶段。

必备诊断：

- `agentkit plugins list`：基于 generated import manifest 和 `pluginkit.Lookup` 列出可解析的 kind、构造函数形态和返回类型。
- `agentkit config resolve --preset coding`：输出 Preset、Feature、override 展开后的 `pluginkit` root graph。
- `agentkit config graph --preset coding`：输出实例 id、kind、deps 和 root id。
- `agentkit config explain <id>`：展示某个实例配置来自哪个 preset、feature、override 或 CLI flag。
- `agentkit build dry-run --preset coding`：调用 `build.Build` 做类型检查和依赖检查，但不运行 Runner。
- `agentkit session replay <id>`：从 Session 日志重放模型可见上下文。
- `agentkit hooks list`：展示已装配 hook 顺序和提供插件。

日志使用 Go 标准库 `log/slog`。`cmd/agent` 默认写入 `~/.agentkit/agent.log`，避免干扰 CLI TUI。每条启动、停止、工具执行、LLM 请求、审批决策日志都应带 `plugin_id`、`plugin_kind`、`session_id`、`agent_id` 或 `tool_call_id`。

错误分类也应统一，便于日志、CLI、SDK 和模型可见错误复用：

| 分类 | 场景 |
|---|---|
| `ConfigError` | 配置无效、未知字段、Preset / Feature 合并冲突 |
| `BuildError` | unknown kind、重复 id、deps 类型不匹配、构造函数失败 |
| `PluginError` | 插件启动、停止、依赖声明或配置 schema 失败 |
| `PolicyError` | 权限拒绝、审批拒绝、安全策略拒绝 |
| `ToolError` | 工具输入无效、执行失败、超时、结果超限 |
| `LLMError` | 鉴权、限流、上下文超限、流中断、provider 响应非法 |
| `SessionError` | 持久化、读取、重放、事件版本不兼容 |

### 10.1 Langfuse 导出

`telemetry/langfuse` 经 `cap/telemetry` 接口与 `runtime/telemetry` 旁路导出 turn 链路到 Langfuse UI。Session JSONL 仍是权威事实源；导出失败写 `slog.Warn`，不阻断 turn。

`telemetry/none` 与 `telemetry/langfuse` 分属 `plugins/telemetry/none` 与 `plugins/telemetry/langfuse`。只导入 none 的二进制不会链入 Langfuse SDK 与 OpenTelemetry。

导出支持两种 Langfuse ingestion 接口，由 `ingestVersion` 选择（默认 `v4`）：

- `v4`（默认）：OpenTelemetry OTLP/HTTP 接口 `POST {baseUrl}/api/public/otel/v1/traces`（带 `x-langfuse-ingestion-version: 4` 头），适用于 Langfuse server v4。Trace/Span/Generation/Event 翻译成 OTel span（Generation 带 `langfuse.observation.type=generation`，Event 为零时长 span），turn ID 派生为 OTel trace ID（UUID 直接映射，其他取 SHA-256 前 16 字节），属性映射见 `plugins/telemetry/langfuse/langfuse_otel.go`。
- `v3`：旧批处理接口 `POST {baseUrl}/api/public/ingestion`（henomis/langfuse-go SDK），适用于 Langfuse server v3 及更早。

| AgentKit | Langfuse | 插入点 |
|---|---|---|
| RunTurn | Trace `agent.turn`（input 为结构化 JSON，含 `attachments`；metadata 含 `turn_id`、`model`、`workspace_key`、`attachment_sources`（逗号分隔 workspace 路径，无 base64）、`usage_*_tokens`、`steps`、`stop_reason`）；当入站带附件时，turn 起始额外发一个独立 Span `inbound.attachments`，metadata 含 `attachments`（每条附件 `type`/`mime`/`source`/`origName`/`bytes`，`bytes` 为入站落盘时的真实文件大小）、`attachment_count`、`attachment_bytes`（总字节数），便于在 Langfuse 上按附件大小/类型过滤 | `loop.Dispatch` |
| Loop 子 agent 委派 | 独立 Trace `agent.turn`（`sessionId` 为子 session；`agent_id` 为实际 Loop agent，如 `cursor`；async 委派同样在后台 goroutine 导出） | `subagent/loop-agent.runChild` |
| LLM 准备 | Span `agent.step.prep`（history hydrate、tools.Visible、prompt.Assemble）；hydrate 图片经 `FitForVision` 压缩后注入 vision 时发 Event `vision.hydrate`（attrs 含 `path`、`mime`、`out_bytes`（压缩后字节数）、`source`（`attachment_ref` 入站附件 / `read_tool` read 工具读图）），便于核对图片压缩是否发生及压缩后大小 | `agent.runStep` + `derive.PrepareMessagesForLLM` |
| LLM 调用 | Generation：创建时 `Model` / metadata 为 **planned**（每步 `effectiveModel`：`sessbind.ResolveEffectiveModel`，session 键经 `ResolveActiveSessionID` 与 `/model` 一致）；结束时由 `runtime/llm` 写入 **actual**（router 默认、openai `config.model`、fallback 成功候选），Langfuse **GenerationEnd** 更新 `model` 为 actual，若与 planned 不同则 metadata 增加 `model_planned`。切换链仍记 Event `llm.fallback`。metadata 另含 `agent_id`、`session_id`、`turn_id`、`tools`；`GenerationMessages` 导出截断与前缀去重同前 | `agent.runStep` + `runtime/llm/actual_model` + `telemetry/langfuse` |
| Tool 执行 | Span（metadata 含 `tool_name`、`tool_call_id`；`read` 额外 `read_path`；`delegate` 额外 `delegate_agent`、`delegate_task`） | `tools.Execute`；Agent 默认走 `ToolBatchRuntime` 时由 `PreflightTool`（拒绝/短路结果）与 `RunToolBody`（实际执行）同样导出 |
| 进程内子 Agent | Span `subagent.<name>`（planned `model` 与实际 LLM 调用同走 `sessbind.ResolveSubagentModel`：md `model:` → `global models["sub:<名>"]`（`/submodel <名>`）→ wildcard `models["sub:*"]`（`/submodel *`）→ 父 agent global；metadata 另含 `subagent`、`child_session`、`delegate_task`）；实际调用 model 以子树内 `llm.generation` 为准 | `subagent/inprocess` |
| Compaction | Span `compaction.apply`（仅最外层 `ApplyAll` 一条：pipeline / token-limit / summary 嵌套调用不再各打一条。input 为 `automatic` 或 `force`；metadata / output 含 `tokens_before`、`tokens_after`、`chars_*`、`messages_*`、`applied`、`duration_ms`。无 service 或未实际 apply 时不导出；`Session` 非空时还要求真正落盘 session/compaction 事件（prune-tool-results 等仅内存修剪的服务每步重复 Applied，不产生 span）） | `runtime/compaction.ApplyAll` |
| MCP 初始化 | Span `mcp.init`（读 mcp.json、连接并 initialize 各 server、ListTools 发现工具；无 server 时不导出） | `tool/mcp.reload` |
| OpenAPI 初始化 | Span `openapi.init`（读 api.json 与引用 spec、解析 operation；无 API 时不导出） | `tool/openapi.reload` |
| Turn token 汇总 | Trace metadata `usage_*_tokens` | `loop.Dispatch` + `agent.recordUsage` |

```sh
export LANGFUSE_PUBLIC_KEY=pk-lf-...
export LANGFUSE_SECRET_KEY=sk-lf-...
go run ./cmd/agent -config presets/langfuse.yaml "hello"
```

## 11. 测试策略

平台内建 `testing/agenttest` testkit，而不是让插件作者手写大量 runtime 装配。测试仍应走 `pluginkit` 注册和构建路径，避免生产与测试两套装配逻辑。完整分层、命令与 CI 见 [guides/testing.zh.md](guides/testing.zh.md)。

```go
func TestReadFileTool(t *testing.T) {
    graph := map[string]any{
        "tool": map[string]any{
            "use": "tool/fs-memory",
            "config": map[string]any{
                "files": map[string]string{"README.md": "hello"},
                "tools": []string{"read"},
            },
        },
    }

    pack := agenttest.Build[agentkit.ToolPack](t, graph, "tool")
    tool := agentkit.First(pack)
    result := agenttest.CallTool(t, context.Background(), tool, `{"path":"README.md"}`)
    // assert on result text...
}
```

测试层级：

| 层级 | 目标 |
|---|---|
| Plugin contract test | 验证插件 kind、构造函数签名、配置 decode 和 deps 注入 |
| Config resolve test | 验证 Preset 继承、Feature 展开和 overrides 的最终 root graph |
| Build graph test | 验证 unknown kind、重复 id、缺失依赖、类型不匹配和循环依赖 |
| Import coverage test | 验证配置引用的 Plugin Kind 已经通过 generated imports 注册 |
| Tool test | 验证输入输出、错误、权限、结果截断 |
| Loop replay test | 用 fake LLM 和固定工具调用重放 Turn / Step |
| Session golden test | 验证模型可见内容能从日志重建 |
| Preset smoke test | 用真实配置 `build.Build[agentkit.Runner]` 启动最小 Runner |

分阶段落地与后续目标见 [roadmap.zh.md](roadmap.zh.md)。

## 12. 关键取舍

| 主题 | 建议 |
|---|---|
| 动态插件 | 第一版使用 `init()` + import 生成器 + `go run` 重启，不做源码解释 |
| 注册时机 | `init()` 只 `pluginkit.Register(kind, New)`；IO、goroutine、hook 装配只发生在 Runner root 构建后 |
| 插件 API | 普通作者返回 `agentkit` 语义接口，高级作者也不绕过 `pluginkit` |
| 服务容器 | 不设计独立容器；依赖只通过 `Deps` struct 和 `build.Build` 注入 |
| 事件系统 | 对外暴露 typed hooks，Hook Runtime 作为 AgentKit 内部实现；作者不调用 `next()` |
| 工具执行 | 唯一 enforcement 是 Policy Plane 的 `allow` / `deny` / `ask`；hook 只变换或观察 |
| 能力拆分 | 单包起步，出现多个 provider 或 consumer 后再拆 |
| 配置 | MVP 直接使用 `pluginkit` root graph；Preset / Feature 只是生成 root graph 的上层语法 |
| 安全 | 策略在执行路径 enforcement，不能只靠 prompt 或工具隐藏 |
| 日志 | 使用 `slog`，所有关键日志带稳定对象 ID |

## 13. 总结

Go 版 Agent Harness 的核心不是自研一套插件内核，而是在 `pluginkit` 的最小装配模型上提供低心智负担的 Agent 平台。插件作者只注册 Go 构造函数并返回语义接口；应用组装者通过 root graph 声明 Runner、Platform、Loop、Agent、LLM、Tools、Policy、Session 的组合；运行时维护者把复杂度集中在 Agent Spine、Policy Plane、Session replay 和诊断工具中。

最小可行设计由四部分组成：AgentKit Developer Kit、PluginKit Assembly、AgentKit Runtime、Capability Packs。Developer Kit 决定易用性，PluginKit Assembly 决定装配一致性，AgentKit Runtime 决定产品行为，Capability Packs 决定扩展空间。
