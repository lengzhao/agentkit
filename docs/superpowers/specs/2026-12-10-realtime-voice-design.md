# 实时语音接口与插件装配设计

日期：2026-12-10。状态：设计已作为语音实施计划基线，尚未实现；协议与容量能力验证后冻结实际契约。

用户已要求按此设计整理语音实现计划：[开发顺序与验收标准](../plans/2026-12-10-realtime-voice.md)。本轮仅更新文档，不进入实现；视频继续延后。

用户已确认：方案 B，由豆包负责实时对话，AgentKit 负责受控工具执行；先语音，再增加视频。本轮只设计，不修改接口、源码、可执行配置或生成文件。下文 Go 签名与 YAML 是评审材料，不能直接编译或运行。

调研基线：本地 `main` / `946bfc3`，未核对远端最新版本。背景及官方资料见 [调研文档](../../guides/doubao-realtime.zh.md)。

## 1. 设计结论与适用范围

保留现有 `Runner → Loop → Agent` 主链，将一通电话建模为 `agent/realtime` 的一次长 `RunTurn`。通话开始只产生一条调度消息；媒体流经明确注入的实时通道，不逐帧进入 Loop。

建议首版新增四个 kind：

| Kind（提案） | 职责与返回能力 | 不承担的职责 |
|---|---|---|
| `platform/realtime-web` | 浏览器 HTTP/WS 入口；实现现有 Platform、PlatformIdentifier、permission.Capable、ShutdownHookProvider | 模型协议、工具执行 |
| `realtime/channels` | 提供有类型的入口注册与 Agent 认领能力，绑定通道和可信身份 | 路由解析、Session 存储、工具或模型执行 |
| `agent/realtime` | 实现现有 Agent、AgentSessionStore；持有通话状态机、记录及工具编排 | 网络监听、供应商 JSON 编解码 |
| `realtime/doubao-seeduplex` | 提供新 `realtime.Provider`，转换豆包语音协议 | 客户端身份、权限审批、持久化 |

协调逻辑放在 `runtime/agent/realtime` 内，不再额外增加一个 coordinator 插件。跨组件契约放 `cap/realtime`，不改 LLMProvider、Platform、Agent、TurnInput 的现有签名；新契约本身仍需用户明确确认。

### 首版的边界建议

- 首个客户端为浏览器；先提供独立语音 preset，避免默认 CLI/IM 配置受影响。
- 每通电话创建新会话，使用服务端生成的 delivery route；结束后保留审计记录。首版不恢复上一通电话的模型上下文，也不与文字 Agent 共写同一会话。
- 一通电话占用一个 Runner 并发名额；另设入口连接数及 pending 数限制。超出容量及时拒绝，不排队积压媒体。
- 第一版使用固定工具目录、顺序执行工具、结构化按钮审批。语音中的“同意”不构成权限批准。
- 首版不自动重连模型、不自动重放工具；断线明确结束当前电话，用户可重新发起。
- 视频阶段在同一通话架构上增加图片帧能力，不增加第二套执行链。

这些是本设计的工程建议，不是用户额外提出或已批准的要求。

### 为什么采用长回合

现有 `runtime/runner/dispatch.go` 才是同 Session 保序与并发槽的 owner；Loop 自己不持有队列锁。`runtime/loop/loop.go` 创建 TurnID、执行身份、权限 Control 和 outbound 包装，但不替 Agent 写入用户消息。让 `agent/realtime` 在这一层运行，可以复用这些能力，并由该 Agent 记录真正的语音输入，而不是保存一条假的“用户说：开始通话”。

替代方案是独立实时 Runner，需要重新接入调度、权限、上下文与关停，首版改动更大。把实时模型伪装成现有 LLMProvider 则无法表达持续上行音频与取消单次回复。因此优先选择长回合方案。

## 2. 装配关系与身份

```mermaid
flowchart TB
    R[runner.default：现有 runner] --> P[platform.default：realtime-web]
    R --> L[loop.default：现有 loop/default]
    L --> A[agent.voice：agent/realtime]
    P --> C[realtime.channels：通道绑定]
    A --> C
    A --> D[realtime.provider：doubao-seeduplex]
    A --> T[tools.voice：现有 tools/runtime]
    A --> S[SessionStore / filesystem / workspace]
    A --> Q[现有 PromptAssembler]
    D --> K[现有 credentials.Store]
    P -.通话开始与审批回复.-> R
    P <-->|有界媒体通道| A
```

| 标识 | owner 与含义 |
|---|---|
| CallID | 服务端生成，一次电话；用于 WS 生命周期和审计，不代替 SessionID |
| TurnID | 入口生成并通过现有 `MetadataTurnID` 传递；Loop 沿用，用于通道认领及 outbound 关联 |
| delivery Route | 平台生成，使用其自身 namespace 及服务端随机目标；客户端不能提交任意 Route |
| Conversation / SessionID | Runner 按既有 envelope、scope、active-session 规则解析；Agent 只读最终上下文 |
| Actor、Workspace、AgentID | 身份由认证入口及配置确定，Workspace 由既有解析流程确定；不从媒体 payload 采信 |
| ProviderSessionID / ResponseID | 供应商会话与回复关联；不作为用户或租户身份 |
| ToolCallID | 本地稳定 ID，包含 CallID 隔离；单独记录与供应商 call_id 的映射 |
| execution.Identity | 复用 Loop 根执行，工具子执行保持 ParentID 和 RootTurnID 归属 |

入口只接受新电话，不提供 `/new`、`/agent`、`/model` 或任意会话重绑定。`agent/realtime` 必须验证上下文 AgentID 与配置一致，不能默默替换 Runner 路由结果。独立 preset 只挂一个实时 Agent。

## 3. 新公共契约：实时模型 Provider

以下签名属于拟新增的 `cap/realtime`，是领域接口草案，不是实现代码。

```go
type Provider interface {
    Open(context.Context, OpenOptions) (ModelSession, error)
}

type ModelSession interface {
    SendAudio(context.Context, AudioFrame) error
    SetMuted(context.Context, bool) error
    SubmitToolResult(context.Context, ToolReply) error
    CancelResponse(context.Context, ResponseID) error
    Recv(context.Context) (ModelEvent, error)
    Close(context.Context) error
}
```

### 配置和数据类型

| 类型 | 拟定字段及约束 |
|---|---|
| `OpenOptions` | `Instructions string`、`Tools []agentkit.ToolSpec`、`Input AudioFormat`、`Output AudioFormat`；首版不含历史恢复或任意 extension map |
| `AudioFormat` | `Encoding AudioEncoding`、`SampleRateHz int`、`Channels int`；首版公开枚举仅含 PCM S16LE，单声道；实际组合由 provider 验证 |
| `AudioFrame` | `Seq uint64`、`OffsetMS int64`、`DurationMS int`、`Data []byte`；序号单调递增，偏移相对本通话媒体时钟；payload 长度与格式必须匹配 |
| `ResponseID` | 不透明 string；由适配器提供稳定映射，不能由客户端指定模型回复 ID |
| `ToolReply` | `ResponseID ResponseID`、`CallID string`（供应商标识）、`Result agentkit.ToolResult`；三者必须与已接收的调用映射一致 |
| `ModelEvent` | `Seq uint64` 与一个且仅一个有类型的 payload；本地顺序号由适配器生成，不假定供应商提供全局序号 |
| `Failure` | `Code FailureCode`、`Message string`、`Fatal bool`；Code 为 auth / quota / protocol / unsupported / network / timeout；错误消息脱敏 |

模型参数如 endpoint、model version、voice、凭据引用仅放具体 provider.Config。OpenOptions 没有 SessionID、Route 或密钥，避免模型适配器依赖业务路由。供应商 session ID 从 Ready 事件回传用于审计。

### ModelEvent 的封闭联合

| Payload | 字段 | 协调器行为 |
|---|---|---|
| `Ready` | ProviderSessionID、协商后的输入/输出 AudioFormat | 确认后才允许客户端上行媒体 |
| `InputTranscript` | ItemID、Text、Final；可选已验证的输入 Seq 范围 | partial 只展示，final 去重落盘；没有范围时不伪造音频与文本精确对齐 |
| `InputActivity` | ActivityID、Phase（started / stopped）、可选已验证的音频 Seq 位置 | started 驱动自然插话和未运行工具意图撤销；与客户端推测分开 |
| `ResponseStarted` | ResponseID | 分配本地回复 epoch，开始记录 |
| `AudioOutput` | ResponseID、AudioFrame | 记录后发送客户端；只接受活动 epoch |
| `OutputTranscript` | ResponseID、Text、Final | 与音频共享回复归属；中间文本不当作最终模型历史 |
| `ToolCallsReady` | ResponseID、Calls，Calls 每项有供应商 CallID 与 agentkit.ToolCall 的名称、完整参数 | 参数校验、记录、顺序执行；不能根据参数 delta 执行 |
| `ResponseEnded` | ResponseID、Status（completed / canceled / failed）、可选 Usage | 终结回复；不代表整通电话结束 |
| `Failure` | 上述错误结构 | 非致命错误有界处理，致命错误关闭电话 |

Usage 使用独立的可选模态计数指针（audio/text input/output tokens，以及供应商确有提供的 total），缺失保留为未知，不用字符数冒充计费 token；`agentkit.Usage` 的聚合只填可确认项目。供应商原始响应可选存入脱敏诊断附件，不作为无类型公共事件发送。

### 并发、确认与取消

- 一个 goroutine 调用 Recv；协调器将上行方法提交给单一 writer，不允许多个 writer 竞态写 WS。Close 可与读写并发，幂等且解除阻塞；ctx 截止必须生效。
- SendAudio 成功表示适配器已写入传输层，不代表服务端已经处理。记录 `prepared → write_ok / write_failed / outcome_unknown`，不能宣称网络“恰好一次”。
- Open 在建立连接后返回；Ready 在服务端接受 session 配置后产生。ready 超时关闭，不提前显示可说话。
- 首版同一时刻只允许一个活动回复。CancelResponse 只取消指定旧回复；已终结回复重复取消为幂等 no-op。若供应商不支持指定 ID，适配器必须校验 ID 仍是当前活动回复后才能发送取消，绝不能取消更新的回复。
- 供应商缺少回复 ID 时只能在明确的事件边界内生成本地 ID；无法归属的晚到事件按协议错误关闭。此项必须由真实协议验证通过，不能根据相似事件名猜测。
- 服务端确认取消与本地立即停止播放分开。等待取消确认超时结束连接；没有确认不能无限等待或误将下一轮音频归到旧回复。

## 4. 新公共契约：入口通道与认领

通道插件是两个消费者间的显式依赖，不是第二套服务容器。配置图注入同一个实例，通过公开接口访问，不用全局 map、匿名类型断言或具体实现导入。

```go
type IngressRegistry interface {
    Register(context.Context, Registration) (PendingCall, error)
}

type AgentRegistry interface {
    Claim(context.Context, ClaimRequest) (ClaimedCall, error)
}

type PendingCall interface {
    Withdraw(context.Context, string) error
}

type ClaimedCall interface {
    ID() string
    Client() Client
    Finish(context.Context, string) error
}

type Client interface {
    Recv(context.Context) (ClientInput, error)
    Send(context.Context, ClientOutput) error
    Close(context.Context) error
}
```

`Registration` 包含 CallID、TurnID、ExpectedEnvelope 和 Client；ExpectedEnvelope 仅填入口拥有的 Route、Actor、AgentID，不预先填写未知的 Workspace 或 Conversation。`ClaimRequest` 包含 TurnID 和从当前 ctx 读取的最终 TurnEnvelope。

认领时必须逐项校验原始 Route、Actor、AgentID；再锁定 Runner 解析的 Conversation 与 Workspace。Claim 不能只凭一个字符串取出 socket，不能接受缺少认证绑定的注册。TurnID 由入口产生，浏览器不允许覆盖，认领一次后重入返回 already_claimed。

PendingCall 的 ctx 绑定入口连接与 claim 超时；Claim 后由 ClaimedCall 接管完成权，但断连仍使 Client.Recv 返回终态错误。Withdraw 在 pending 时阻止后续 Claim，在 claimed 时只发出终止信号，不能提前释放活动执行的配额。Finish 关闭通道并在 Agent 清理完成后释放占用，幂等；断连、超时、shutdown 与 Finish 的竞态均不得复活旧电话。

### ClientInput / ClientOutput

均使用有类型的封闭联合，每条只有一个 payload。它们是 AgentKit 浏览器协议，不原样透传豆包协议。

| 方向 | Payload | 字段与行为 |
|---|---|---|
| 上行 | `AudioInput` | AudioFrame；ready 前拒绝，不缓冲未授权采集数据 |
| 上行 | `MuteChanged` | Muted bool；入口验证频率，适配器发送对应静音协议 |
| 上行 | `InterruptRequested` | 客户端观察到的 PlaybackEpoch、Source（button / local_vad）；只停止对应播放，服务端据当前状态决定取消模型回复 |
| 上行 | `PlaybackProgress` | PlaybackEpoch、已播放 Seq、已播放采样数；只用于记录播放进度，不能用来授权操作 |
| 上行 | `HangupRequested` | 无业务身份字段；结束当前绑定电话 |
| 上行 | `StopExecutionRequested` | 当前本地 ToolCallID；只停止该电话绑定的工具子执行，不挂断、不取消其他执行；未知/已结束 ID 为幂等 no-op |
| 下行 | `CallState` | CallID、状态、可选已解析 SessionID、AudioFormat、Reason |
| 下行 | `PlaybackAudio` | ResponseID、PlaybackEpoch、AudioFrame |
| 下行 | `Transcript` | ItemID 或 ResponseID、说话角色、Text、Final |
| 下行 | `ClearPlayback` | PlaybackEpoch、原因；客户端清空该 epoch 缓冲并拒收其后续帧 |
| 下行 | `CallFailure` | 脱敏 Code、Message、Fatal |

**现有业务事件另走 `TurnInput.Emit → Platform.Send`**：turn/start、turn/end、permission/request、permission/resolved、tool/call、tool/result。平台在 WS 上将其封装为 `agent_event`，保持现有 payload 结构，按 TurnID 匹配活动连接。平台内部只有一个 socket writer，序列化这一路和 Client.Send；控制事件享有优先级及保留队列容量。

审批回复不进入 Client.Recv：平台根据已认证连接填入原路由与 Actor，将带 RequestID 的结构化回复转换为现有 permission.Reply / MessageEvent，送 Runner.TryDeliverPermission 路径。Conversation 来自该连接已观察到的服务端 permission/request，客户端即便传入也不能替换。该路径不等待媒体 writer 或工具 worker 完成。

## 5. 开始、结束与生命周期

```mermaid
sequenceDiagram
    participant B as 浏览器
    participant P as realtime-web
    participant H as channels
    participant R as Runner / Loop
    participant A as agent/realtime
    participant D as 豆包
    B->>P: POST 创建短时单次通话票据
    B->>P: WS + 票据
    P->>H: Register(可信身份, TurnID, Client)
    P->>R: 通话开始 MessageEvent
    R->>A: RunTurn(已解析 ctx)
    A->>H: Claim(TurnID, 最终 Envelope)
    A->>A: 会话准备、记录、执行注册
    A->>D: Open(提示词、工具、音频格式)
    D-->>A: Ready
    A-->>B: CallState(active)
    B->>A: AudioInput
    A->>D: 记录后 SendAudio
    D-->>A: AudioOutput / ToolCallsReady
    A-->>B: 播音 / 审批与执行事件
    B->>A: Hangup
    A->>D: Close
    A->>A: 结束工具、记录终态
    A->>H: Finish
    A-->>R: RunTurn 返回
```

### 入口 HTTP 草案

- `POST /realtime/v1/calls`：认证后签发短时、单次、绑定用户及允许 Origin 的票据，分配 CallID/TurnID/Route；body 不允许直接传 AgentID、Workspace 或 SessionID。
- `GET /realtime/v1/connect?ticket=...`：WS 升级并原子消费票据；票据不得写入访问日志，响应不包含火山密钥。
- 最小调试入口仅绑定 `127.0.0.1`，使用配置的单个用户和浏览器 POST Bearer 认证。应用 token 只驻留页面内存，不嵌入静态文件，不放 WS URL。生产多用户由可信认证网关处理，剥离并重写身份头；直接暴露此调试认证不能声称具有多租户安全。
- WS 校验精确 Origin、消息大小、序号、格式和速率。首版不复用 `platform/http` 的全局 DefaultServeMux；由入口自有 server/mux，避免构造时注册全局路由。

创建票据不占 Runner 名额；WS 接入时占平台 pending/active 配额。独立 preset 中 `maxCalls ≤ runner.maxConcurrentTurns`，没有额外文字入口抢占槽位。若进入调度后 claim 超时，先撤销 PendingCall，未来排到的旧开始消息必须在 Claim 失败后立即返回，不连接豆包、不执行工具。失败不得记录虚假的用户输入。

通话开始 MessageEvent 使用 `Message{Role:"user", Content:nil}` 作为控制信封，Envelope.AgentID 指定已配置的 voice，MetadataTurnID 为服务端预分配 ID；Role 不可为空，否则当前 Runner 会忽略。该信封不作为真实用户发言传给模型，也不写 user/message。入口仍记录调用来源，真实用户音频与转写由 Agent 单独记录。媒体输入、打断和停止工具都不生成新的普通用户 MessageEvent；审批回复只填现有 Reply 字段，避免误触发文本 steer/follow-up 或自动废弃审批。

### owner 与关停

- 入口在首次 Receive 时启动监听，其启动错误直接作为 Receive 错误返回。构造阶段只检查配置，不监听、不连接云端。
- 平台实现现有 ShutdownHookProvider，hook 只停止接入并取消 ctx，不阻塞；真正的连接关闭和等待在 Receive 派生生命周期及 Agent 清理中完成。
- Agent 认领后将通话主 ctx 以既有 `cap/execution.Registrar.RegisterExecution` 注册到 Loop Control；不能假定 Loop 的根身份赋值已经注册了取消回调。
- 工具与权限 Broker 从 ctx 取 OutboundEmit，而 Loop 在 runTurn 只将带 TurnID 的包装交给 input.Emit。因此实时 Agent 必须先 `rctx.ContextWithOutboundEmit(ctx, input.Emit)`，再建立工具上下文；否则审批事件缺少 TurnID，平台不能正确回送。并沿用已准备的 Session、WorkspaceService 与 execution identity，不创建另一份权限 Control。
- 模型读协程、客户端读协程、writer、工具 worker 全部由通话主 ctx 拥有。通话结束后等待其退出，再释放 claim。任何工具若不能响应取消，电话进入 closing、保持占用并拒绝继续调用；到进程关停期限仍不退出时标记执行结果未知，不声称已完成。
- 记录 turn/end、关闭模型与释放通道使用独立的短清理 deadline，禁止无限 `WithoutCancel`；关停顺序不依赖 build 图 hook 遍历顺序。

### 双层状态机

通话：`pending → opening → active → closing → closed`，任意未终结状态可因错误进入 closing；只有 active 接收音频。

回复：`idle → generating → completed`，或者 `generating → canceling → canceled`；文本结束、ASR 结束、工具结果返回均不能单独代表回复完成。

工具执行是另一个子状态：`queued → validating → awaiting_permission / running → result_recorded → returned / undeliverable`。不能将“有工具正在运行”等同于“播放器正在播音”。

自然插话以 provider.InputActivity.started 为服务端依据，不能等到最终转写才处理。浏览器本地 VAD 可先清空播放缓冲并发送 local_vad 来源的 InterruptRequested，以降低可感延迟；这类推测可取消当前回复，但不能单独撤销审批或工具意图。按钮 interrupt 是明确操作，可撤销未 running 的旧意图。服务端以 ActivityID 和 PlaybackEpoch 去重，随后到达的 provider 活动事件不能再次误取消新回复。若供应商不提供可可靠映射的用户活动事件，该模型版本不能验收为自然全双工，需修订方案而不是用 ASR final 偷换触发时点。

## 6. 工具、审批和打断的具体规则

核对 `runtime/tools/runtime.go`、`batch.go` 后确认：现有 tools/runtime 已包含过滤、策略、审批、BeforeTool/AfterTool、超时及观测。无需再增加一套 executor 或重复跑 policy；但 Session 的工具调用/结果写入仍由 Agent 承担。为准确区分审批阶段与已开始的副作用，实时 Agent 的 tools 依赖明确要求现有 **agentkit.ToolBatchRuntime**，不能只要求 ToolRuntime 后再偷偷断言。

首版不直接注入默认 tools/deferred：它的自动披露、模型上下文窗口和 turn 内 reveal 状态面向现有文本回合。独立 `tools.voice` 使用现有 tools/runtime，固定少量工具，每通电话开始时调用 Visible，记录 schema 快照，Open 时传给模型。通话中动态工具更新暂不支持；需要重开电话。执行时仍由 tools/runtime 重新验证可见性和策略，模型曾看到工具不等于始终获得执行权。

### 每次调用的固定顺序

1. 接收完整工具参数，验证 JSON、参数大小、声明过的工具名称及 schema；未知工具返回结构化拒绝。
2. 使用 `(CallID, provider CallID)` 查重；同 ID 参数不同是协议错误。生成稳定本地 ToolCallID，映射落盘。
3. 每个完整工具批次写一条包含 ToolCalls 的 assistant/message，再按调用写 tool/call 审计事件，引用相同本地 ID。现有 derive 从 assistant/message.ToolCalls 和 tool/result 重建，忽略独立 tool/call，故不能只写 tool/call。若同一 ResponseID 的最终转写晚到，将它保存在 realtime/response 中，不再补一条带相同 ToolCalls 的 assistant/message；工具返回后的最终自然语言回复可单独投影。
4. 创建受主通话取消管理的工具子执行，绑定当前 Session、工作目录、WorkspaceService、OutboundEmit 和原权限 Control。通过现有 execution.Identity 与 Registrar 管理子取消；不使用要求另建 history 的 NewChild，也不覆盖当前 SessionID。首版逐个执行，不并行等待多个审批。
5. 顺序调用 `PreflightTool`，得到 result、updatedCall、runBody、err；runBody 为 false 时直接进入结果阶段。为 true 时，经主状态机授予 running 许可，再以同一 updatedCall 调用 `RunToolBody`，保留其 approved catalog runtimeState。插话撤销与授予 running 许可由同一 owner 串行处理：已经撤销就不能启动 body，已经授予则按运行中规则处理。审批或 BeforeTool 修改过的最终参数单独记入 tool-link 审计，不篡改供应商原始调用记录。deny、timeout、cancel 和失败都转为有类型终态；IsTurnAbort 等致命错误不能伪装为成功继续。
6. 使用现有结果存储/截断能力准备模型可见结果，先写 tool/result，再 SubmitToolResult；记录实际上送的截断内容及附件引用。写入失败则停止，不将未记录结果发送模型。
7. 对同一调用重复事件仅返回已记录结果；若进程曾在执行中断开，结果标记 unknown，禁止自动再执行。此处提供去重与可审计终态，不承诺跨进程副作用恰好一次。

工具结果在本地持久化后、网络发送前崩溃的窗口仍存在；供应商是否收到可能未知。首版不自动恢复这通电话，从而避免盲目重发造成新的决策链。

### 插话处理决策表

| 场景 | 首版行为 |
|---|---|
| 用户在普通回复中插话 | 立即 ClearPlayback，作废旧 epoch；取消对应模型回复，继续收音 |
| 工具尚在排队或等待审批 | 插话撤销旧工具意图：取消其等待 ctx，旧审批回复不再生效；返回 canceled 终态或记为 undeliverable |
| 工具已开始运行 | 普通插话不自动取消已经启动的副作用；工具继续到明确终态，在当前 call 中保持唯一执行；新工具调用先排队或返回 busy，不叠加副作用 |
| 用户明确点击停止任务或挂断 | 停止当前通话工具 ctx；工具的实际副作用状态按返回结果或 unknown 记录，不能说“已回滚” |
| 旧回复被取消后工具晚到 | 先记录结果；仅在适配器仍确认原 call_id 可接收结果时回传，否则标记 undeliverable。绝不能改绑到新回复或新电话 |
| 服务端先因用户说话产生新回复 | 与显式 Interrupt 使用同一 epoch 作废逻辑，去重处理；是否有足够协议边界识别须在协议验证中确认 |

“停止任务”通过上述 StopExecutionRequested 触发，不把自由口语直接转换为权限或取消命令，不能将普通 Interrupt 悄悄扩大为取消工具。

审批只允许发起通话的认证用户，使用现有 `permission.Capability{Interactive:true, AnswerScope:ScopeAsker}`；建议默认 15 秒超时，拒绝 allow_all 及审批修改参数，首版只暴露 allow/deny。入口的权限 capability 与实际 UI 必须一致。单次调用总预算建议 45 秒，包含排队最多 5 秒、审批最多 15 秒、body 最多 20 秒及记录/交付最多 5 秒；总 deadline 可提前耗尽，阶段不能各自重新获得完整预算。供应商等待窗口不足以支持该时长时，应先缩短有界预算或拒绝该工具，不靠无限等待掩盖限制。

## 7. 会话与媒体记录

### 记录 owner

实时 Agent 是本通话唯一 Session 写入 owner；读事件、工具 worker 和媒体 writer 的记录请求经有界串行写入队列处理。tools/runtime 的 hook 不再另外写同一份历史。

Open 前记录实际组装后的 instructions、工具 schema 快照及其 hash、供应商端点与模型版本、音色和协商格式，包含所有真正发送的系统上下文；不记录密钥。否则即使保存了媒体，也不满足模型可见输入可重建。首版 PromptAssembler 仅选静态语音 persona，需引入 memory/skills/AGENTS 时同样保存其最终组装内容。

沿用现有 SessionStore、Session.Append 和 sessevents 生命周期与工具事件，不新建会话数据库。首版不挂续跑、自动压缩、learning 或 turn-complete 默认 hooks，以免把一通电话当作 coding 自动续跑。

拟在 `cap/realtime` 定义以下有类型持久化事件和 payload（公开契约评审范围）：

| 事件 | 主要字段 |
|---|---|
| `realtime/call` | CallID、TurnID、阶段、ProviderSessionID、协商格式、关闭原因 |
| `realtime/open-snapshot` | 实际 instructions、工具 schema、模型/音色配置、协议版本及其 hash；绝不含凭据 |
| `realtime/input` | ItemID、最终转写、已知音频 seq 范围或 unknown、媒体引用 |
| `realtime/response` | ResponseID、PlaybackEpoch、最终文本、生成终态、音频引用 |
| `realtime/media` | 方向、序号范围、格式、相对路径、内容 hash、发送状态 |
| `realtime/playback` | PlaybackEpoch、客户端确认播放的采样位置、是否可信到达终态 |
| `realtime/tool-link` | provider CallID、本地 ToolCallID、ResponseID、参数 hash、执行阶段、交付状态 |
| `realtime/usage` | ResponseID、供应商提供的各模态用量；未知字段省略 |

这些事件不是塞进现有 text_delta 的扩展。常规 user/message 和 assistant/message 提供最终文本及合法工具调用/结果的查询投影；多模态重建由实时事件与媒体 manifest 完成，不能宣称现有 DeriveMessages 已能完整恢复音频。

生成内容与用户实际听到内容分别记录：客户端没有确认的播放位置保留未知，停止播放后不能把完整生成文本描述为“用户听到了”。首版不把中断的完整生成回复自动灌入下一通模型历史，因此不依赖未经核实的供应商 truncate 能力。

### 常规消息投影与实时交错

现有 `runtime/session/derive/tool_pairing.go` 遇到下一个 user/assistant 会先给未完成工具补 synthetic interrupted，随后可能丢弃晚到真实结果。因此不能按所有实时事件的到达顺序直接写普通消息。

实时事件始终按实际到达时间立即持久化，作为事实来源。普通消息投影采取完整工具 round 连续写入规则：assistant/message.ToolCalls 打开一个 round；直到该批每个调用都有真实、拒绝、取消或 unknown 结果前，新的用户转写、新回复及新工具批次只保存实时事件，延后普通投影；旧 round 的所有 tool/result 连续提交后，再按原始顺序排出暂存项。每条投影带原始实时 event seq/时间关联，查询方明确这是为配对重排的文本视图，不是模型输入的精确时序。

投影缓冲只保存已落盘事件引用，建议上限 32 项；达到上限结束电话并完成未决执行清理，不能丢失原始事件或继续无限增长。普通 Session.Append 不提供多事件事务，故仅承诺单 owner 连续提交，不承诺原子 block；进程中断的部分 round 由已有修复逻辑及实时 unknown 记录解释，不能触发工具重执行。模型精确可见输入只能从实时记录与媒体重建，不能从这份重排文本视图恢复。

若工具批次的最终文本在调用事件后才到，追加到实时响应记录；已写的 assistant 工具调用消息不重写、不再追加相同 ToolCalls。执行期间的 UI 仍可立即显示实时字幕，查询投影的延迟不阻塞播音。

### 媒体写入策略

首版直接通过 `agent/realtime.deps.fs` 使用现有 filesystem.Service，不再抽象额外媒体存储插件。使用工作区相对路径，如 `realtime/<CallID>/input/<seq>.pcm`；CallID 与文件名由服务端生成，客户端不能提交路径。

实际交给模型的输入和客户端的输出都要可追溯：不可变音频块先原子 Write，写入带 hash 和时间范围的 Session 事件，然后才进入供应商或客户端 writer。初始建议合并 40 ms 音频落盘，再保持 20 ms 分片的实时发送节奏；该缓冲会增加延迟，必须测量。若不能在有界时间内完成记录，则结束通话并报 storage_failure，不无界积压，也不悄悄退化成仅转写记录。

记录成功后网络写入结果另写状态事件；网络成功不代表对端处理确认。崩溃时未出现确认的记录应按发送结果未知处理。保存事件相对顺序，但不伪造供应商内部隐藏状态或精确跨模态时间对齐。

首版有单通媒体字节上限、时长上限和最小磁盘余量策略。自动清理机制后续单独落实，首版不能把一个 retentionDays 配置当作已经具备清理器；文档和 UI 要明确保留位置及手动管理方式。删除媒体后记录审计 tombstone，并明确该范围已不能完整重建，不悄悄保留“可重放”承诺。

## 8. YAML 装配草案

下例拟放 `presets/realtime-voice.yaml`，**本轮不创建该可执行文件**。已存在 kind 与新提案显式标注；沿用 L0 instance-id 整颗覆盖规则，后面的 overlay 覆盖前面的同 ID 配置。

```yaml
# Existing kind. 一通电话占一个 slot；首版独立 preset 不混挂文字入口。
runner.default:
  use: runner
  config:
    sessionScope: channel
    maxConcurrentTurns: 4
    shutdownTimeoutSeconds: 10
    shutdownGraceSecondsOnSignal: 10
    inject: []
  deps:
    platform: platform.default
    loop: loop.default
    sessionStore: sessionStore.default
    workspace: workspace.default
    telemetry: telemetry.default

# Proposed kind. 本地单用户调试入口；生产需要可信认证网关。
platform.default:
  use: platform/realtime-web
  config:
    listenAddr: 127.0.0.1:8031
    path: /realtime/v1/
    authMode: local-token
    userId: local-user
    apiTokenRef: ${env:AGENTKIT_REALTIME_TOKEN}
    allowedOrigins: [http://127.0.0.1:8031]
    agentId: voice
    maxCalls: 4
    maxPendingCalls: 4
    ticketTTLSeconds: 30
    claimTimeoutSeconds: 5
    debugUi: true
  deps:
    channels: realtime.channels
    credentials: credentials.default

loop.default:
  use: loop/default
  config:
    defaultAgent: voice
  deps:
    agents: [agent.voice]
    sessionStore: sessionStore.default
    workspace: workspace.default
    telemetry: telemetry.default

# Proposed kind. 一个实例同时满足 IngressRegistry 和 AgentRegistry。
realtime.channels:
  use: realtime/channels

# Proposed kind. default root 只引用这一个实时 Agent。
agent.voice:
  use: agent/realtime
  config:
    id: voice
    readyTimeoutSeconds: 10
    maxCallSeconds: 600
    idleTimeoutSeconds: 60
    cleanupTimeoutSeconds: 5
    maxMediaBytes: 67108864
    audioQueueMS: 200
    maxQueuedToolCalls: 1
    toolWaitBudgetSeconds: 45
    recordBatchMS: 40
  deps:
    channels: realtime.channels
    provider: realtime.provider
    sessionStore: sessionStore.default
    workspace: workspace.default
    fs: filesystem.local.state
    tools: tools.voice
    prompt: prompt.voice

# Proposed kind. model 与 voice 需用目标账号可用值填写，不提供猜测默认音色。
realtime.provider:
  use: realtime/doubao-seeduplex
  config:
    endpoint: wss://openspeech.bytedance.com/api/v3/duplex/realtime/dialogue
    apiKeyRef: ${env:DOUBAO_REALTIME_API_KEY}
    model: <verified-model-version>
    voice: <verified-voice-id>
    connectTimeoutSeconds: 10
  deps:
    credentials: credentials.default

# Existing kind. 首版只挂一个实际存在的只读工具，验证受控闭环。
# 需要其他业务工具时显式增加工具和 policies，不继承默认完整 coding 工具集。
tools.voice:
  use: tools/runtime
  config:
    defaultTimeoutSeconds: 20
  deps:
    tools: [tool.web-fetch-http.default]

prompt.voice:
  use: prompt/assembler/default
  deps:
    sections: [prompt.voice-persona]

prompt.voice-persona:
  use: prompt/section/static
  config:
    name: voice-persona
    content: |
      你是语音助手，用简短自然的中文回答。
      业务事实需要时通过已声明工具查询，工具失败或审批拒绝时如实说明。
      不宣称未完成的操作已经完成，不把用户普通口语当作权限审批。
```

示例继承 L0 的 credentials.default、sessionStore.default、workspace.default、filesystem.local.state、telemetry.default 和 tool.web-fetch-http.default 及其依赖；实现阶段必须以实际生成图核对可达性与完整依赖，不凭片段认定通过配置验证。该最小工具集可验证 FC 成功与失败；审批验收要另外注入一个会返回 DecisionAsk 的现有或测试 policy，并验证真实权限链，不能以 persona 提示词代替策略。

### Deps 对照与配置规则

| 新组件 | 拟定 Deps JSON tag → 类型 |
|---|---|
| realtime-web | `channels → realtime.IngressRegistry`；`credentials → credentials.Store` |
| realtime/channels | 无外部依赖；返回具体实例同时实现两个显式接口 |
| agent/realtime | `channels → realtime.AgentRegistry`；`provider → realtime.Provider`；`sessionStore → agentkit.SessionStore`；`workspace → workspace.Service`；`fs → filesystem.Service`；`tools → agentkit.ToolBatchRuntime`；`prompt → agentkit.PromptAssembler` |
| doubao-seeduplex | `credentials → credentials.Store` |

新 config 字段也属于待审查的外部行为契约：必填 id、model、voice、密钥引用，超时/容量正数、maxPendingCalls ≤ maxCalls、recordBatchMS 为音频片长的整数倍、工具等待预算覆盖审批与执行预算，且不超过验证后的供应商窗口。必须验证共享的有效关停预算，避免 Agent 清理 5 秒却被 Runner 立即 abandon。

默认能力以未装配表示关闭；配置引用了实时入口却缺 key 时明确报错，不像可选 IM 那样静默裁剪。不得通过通用 disabled 字段假定已有 loader 支持该新 kind 的特殊处理。普通 L0/preset 不增加依赖，只有显式选择此 overlay 才构造实时组件。构造后生成 imports/catalog 的差异需逐项解释。

## 9. 后续视频如何扩展

语音 v1 不先添加未使用的 video 字段或“任意媒体”接口。第二阶段单独评审一个可选 `ImageInputSession` 能力，增加 `SendImage(ctx, ImageFrame)`，由 provider 显式声明支持；ImageFrame 包含 Seq、OffsetMS、MIME、宽高和 Data。浏览器协议同步增加 image input、画面来源与开始/停止事件。

供应商增加 `realtime/doubao-seed-realtime`，仍实现 Provider；只替换 realtime.provider 实例，复用入口、通道、Agent、工具和媒体记录 owner。Agent 必须通过已批准的具名 capability 使用视频，不能断言供应商具体类型。

摄像头/屏幕选择、权限授予和帧采样由客户端负责；服务端再次限制频率与大小。视频帧过期可丢弃，只有实际发送给模型的画面写入可重建记录；丢弃记录不能被描述为模型已看见。API 当前不超过 2 FPS 的约束见 [Seed-Realtime 文档](https://docs.volcengine.com/docs/doubao-voice/seedrealtime?lang=zh)。

## 10. 契约必要性、兼容性与迁移

| 变更 | 必要性与通用性 | 兼容与迁移 |
|---|---|---|
| cap/realtime Provider / ModelSession | 表达双向媒体、单回复取消和工具回传；不依赖豆包业务路由 | 纯新增可选能力，现有 LLMProvider 不扩方法 |
| IngressRegistry / AgentRegistry / Client | 将入口长连接交给已调度 Agent，带身份核对及明确 owner | 不修改 TurnInput；只使用已有 TurnID 关联机制，公开新通道绑定契约 |
| 有类型事件、音频格式和错误 | 避免供应商 JSON 与 text delta 混用 | 默认文本平台不收到媒体事件；持久化消费者需要认识实时 manifest 才能宣称音频重建 |
| 四个新 kind 与 config/Deps | 明确装配边界、凭据和容量 | 不改默认 preset；启用新 overlay 的使用者才需填写参数 |
| 通话生命周期作为长 turn | 复用既有调度与权限 | turn 时长和并发占用不同，观测 UI 需标为通话；不能把 response.done 当 turn/end |

首次实现前要确认的是本文件这组具体契约和行为，而不只是已批准的路线 B。按 [仓库规则](../../../AGENTS.md)，任何实际根包或 cap/* 的接口、字段、事件、行为变更均需明确授权；本次文档不构成已修改契约。

## 11. 验证与交付边界

| 层次 | 必须证明 |
|---|---|
| 通道 | 注册/认领身份匹配；重复 Claim、pending 超时后迟到调度、关闭竞态、配额不提前释放 |
| provider 协议 | Ready、音频格式、静音恢复、打断与取消确认、真实 response/call 标识归属、工具回传和错误映射 |
| Agent | 同 Session 单 owner、回合及回复生命周期分开、工具结果配对、记录失败停止发送、清理不遗留 goroutine |
| 权限 | 正确用户按钮才能批准；伪造 Actor/Conversation/RequestID、过期批准和插话撤销均无效；allow_all 被拒绝 |
| 副作用 | 重复 call_id 不重执行；进程中断保留 unknown；取消播音不自动回滚工具 |
| 背压 | 音频超时有界失败，控制消息优先；maxCalls、pending、maxMediaBytes、磁盘不足均有明确结果 |
| 装配 | PluginKit 生产路径 validate/build；无凭据不拨外网；默认 preset 不变，新增 kind 注册与 catalog 同步 |
| 实际体验 | 首音、插话清缓冲、长通话、工具/审批等待及断线提示；单独记录真实性能和费用 |

代码实现后按仓库入口跑 unit；装配变更增加 integration，并覆盖取消/关停的 race 检查。协议验证必须使用目标账号。当前只做文档检查，以上项目均未执行，不宣称已支持实时语音。

观测使用现有 telemetry exporter：一通电话一个根 turn span，每个回复与工具有独立关联。新增记录 ready/首音耗时、InputActivity 到清播放耗时、上行排队长度、媒体记录耗时、审批等待、工具耗时、取消确认超时及关闭原因。客户端上报时间只作辅助，服务端使用单调时钟计算其自身时段；音频字节和用户完整文本不放入默认指标标签。

### 仍需协议验证的项目

1. Seeduplex 在自动插话与显式取消交叉时，是否提供足够的回复关联信息；模型内部剩余旧回复如何影响后续对话。
2. 工具等待窗口、取消旧回复后是否仍接受原 call_id 结果、工具回传后是否自动继续生成。
3. 最终转写/文本事件顺序及缺失时的处理，供应商是否提供可用音频范围或播放截断语义。
4. 目标账号模型版本、音色、配额、费用和数据保留约束。

官方工具回传按完整参数事件中的 call_id 配对，依据 [Seeduplex 文档](https://docs.volcengine.com/docs/doubao-voice/end-to-end-real-time-voice-full-duplex-version?lang=en)；不能根据其他厂商 Realtime API 经验推断未验证行为。

### 后续顺序

语音实施计划已按本设计整理。实际开发先做目标账号协议验证和计划 G0 的容量能力确认；验证中若发现接口语义不成立，回到本文修订并确认具体差异，再实施语音与验收。视频能力扩展继续延后。
