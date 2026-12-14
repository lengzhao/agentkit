# 实时语音 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让 AgentKit 通过浏览器使用豆包原生实时语音，并以现有权限和执行链完成受控工具调用。

**Architecture:** 保留 Runner → Loop → Agent；一通电话是 agent/realtime 的一个长 RunTurn。realtime-web 与 Agent 通过有身份绑定的有界通道交换媒体，豆包适配器仅负责供应商协议。实时 Agent 统一记录事实与普通消息投影，工具使用现有 ToolBatchRuntime。

**Tech Stack:** 项目现有 Go 1.26.1、PluginKit、SessionStore、filesystem、credentials 和 telemetry；浏览器 Web Audio / AudioWorklet、WebSocket。优先复用锁定依赖中的 WebSocket 库，不在本轮安装、升级依赖；实现前查阅所选库当前官方文档。

**Spec:** [实时语音接口与插件装配设计](../specs/2026-12-10-realtime-voice-design.md)。调研入口：[豆包实时语音接入](../../guides/doubao-realtime.zh.md)。

日期：2026-12-10。状态：**计划草案，全部任务未执行**。用户要求按现有设计整理计划，明确本轮不写代码。文件表、签名、测试名和命令均为将来的实施目标；不是已存在能力。计划基线仍为本地 `946bfc3`，没有核对远端更新。

## Global Constraints

- 只交付实时语音；不增加视频类型、视频 provider、摄像头或屏幕权限、RTC 集成及数字人输出。
- 不修改现有 LLMProvider、Platform、Agent、TurnInput 的签名，不新增 registry，不绕过 Deps、workspace、权限或 execution identity。
- 每通电话新建会话，一通电话占一个 Runner slot；不恢复旧电话、不自动重连模型、不自动重放工具，不与文字 Agent 共写 Session。
- 固定工具目录、顺序执行；审批仅认证发起人按钮 allow/deny，拒绝 allow_all、参数改写与口语批准。
- 默认：maxCalls=4、maxPendingCalls=4、ticketTTLSeconds=30、claimTimeoutSeconds=5、readyTimeoutSeconds=10。
- 默认：maxCallSeconds=600、idleTimeoutSeconds=60、cleanupTimeoutSeconds=5、maxMediaBytes=67108864、audioQueueMS=200、recordBatchMS=40。
- 默认：maxQueuedToolCalls=1，工具总预算45秒：排队最多5秒、审批最多15秒、body最多20秒、记录/交付最多5秒；总 deadline 不重置。
- 语音输入/输出均为 PCM S16LE 单声道；输入16 kHz、输出24 kHz、20 ms分片作为待目标账号确认的初始配置。不能把音视频端点的约束未经验证直接当作语音端点事实。
- 原始输入、组装提示词、工具 schema、实际媒体及工具结果可追溯；先记录再发送，存储故障结束电话，不退化为未声明的仅转写模式。
- 构造函数不监听、不拨外网；shutdown hook 只取消不阻塞，实际清理由生命周期 owner 等待。
- 不覆盖已有改动。实际实施开始时重新核对分支、依赖与项目指令；按仓库公共契约确认要求处理 G0 冻结后的具体差异。
- 本轮不执行云端 demo、申请服务、消耗模型额度、创建实现 worktree、修改源码/配置/依赖、提交或推送。

## Review Focus

1. pending 电话超时后才被 Runner 调度：不能复活连接或消耗模型额度——Task 1/6 的 LateDispatch 测试。
2. 插话与审批完成同时发生：工具 body 只能有一个明确的开始或撤销结果——Task 5 的 InterruptVsPermit 测试。
3. 工具运行中出现下一句用户话及新回复：真实结果不能被历史修复器丢掉——Task 2/5 的 InterleavedRound 测试。
4. 写入结果成功但网络回传确认未知：不能重执行副作用或声称恰好一次——Task 3/5 的 UnknownDelivery 测试。
5. 浏览器未授予麦克风、设备断开或后台暂停音频：界面必须说明状态并释放资源——Task 7 的浏览器验收场景。

## 开发顺序与放行关卡

```mermaid
flowchart LR
    P0[0 协议证据与契约冻结] --> P1[1 契约与通道]
    P1 --> P2[2 记录与历史投影]
    P2 --> P3[3 豆包适配器]
    P3 --> P4[4 实时 Agent 生命周期]
    P4 --> P5[5 工具与审批]
    P5 --> P6[6 Web入口]
    P6 --> P7[7 浏览器语音]
    P7 --> P8[8 装配与离线集成]
    P8 --> P9[9 真实通话验收]
```

| 关卡 | 放行条件 | 未通过时 |
|---|---|---|
| G0 / Task 0 | 目标协议关键语义有证据，具体契约与存储容量口径已冻结 | 可继续资料整理，不能把猜测写成生产接口或承诺完成 |
| G1 / Task 1–3 | 通道、记录及模拟供应商测试通过 | 不进入真实模型 Agent 联调 |
| G2 / Task 4–5 | 离线完整通话、打断、审批和工具历史通过 | 不以简单播音 demo 代替工具闭环验收 |
| G3 / Task 6–8 | 生产 PluginKit 路径、浏览器与回归测试通过 | 不声明 preset 可用 |
| G4 / Task 9 | 真实账号语音和限制场景有记录 | 保留“离线已测、云端未验”的准确状态 |

严格顺序是默认执行顺序，不要求并行代理。每个 Task 是单独可审查的提交候选；代码提交、PR、合并和部署状态分别记录，不能从计划推断已经授权发布。

## 拟定文件结构

以下均为未来路径。除明确列出的生成文件与文档，不默认修改根包、通用 Runner/Loop 或文本 preset。

| 任务 | 创建或修改位置 | 单一职责 |
|---|---|---|
| 0 | `docs/guides/doubao-realtime-protocol-validation.zh.md`；更新 spec | 目标账号证据、事件映射、冻结决策 |
| 1 | `cap/realtime/{provider,model_event,client,channels,records}.go`；`runtime/realtime/channels/{channels,register}.go` | 公共有类型契约、身份核对、认领与配额 |
| 1–8 | `testing/realtimetest/{provider,client,trace}.go` | 可控假模型、假客户端、事件屏障和发送记录；不建立第二套装配框架 |
| 2 | `runtime/agent/realtime/{record,projection}.go` | 媒体与事实写入、普通消息配对投影 |
| 3 | `runtime/realtime/doubao/{config,provider,session,codec,register}.go` | 语音 WS 协议与错误映射 |
| 4–5 | `runtime/agent/realtime/{config,agent,call,state,tools,register}.go` | 通话 owner、取消、工具阶段与预算 |
| 6 | `runtime/platform/realtimeweb/{config,platform,auth,tickets,wire,register}.go` | 独立监听、认证、票据、控制和媒体路由 |
| 7 | `runtime/platform/realtimeweb/ui/{index.html,app.js,audio-worklet.js}`；`ui.go` | 采集、重采样、播放、VAD、审批界面与静态资源嵌入 |
| 8 | `presets/realtime-voice.yaml`；`integration/realtime_voice_test.go`；`plugins/all.go`；`docs/config-catalog.zh.md`；两语言文档/preset索引 | 独立 preset、真实装配路径、生成目录与使用说明 |
| 9 | `docs/guides/realtime-voice-validation.zh.md` | 实际验收清单、结果和限制 |

测试与实现同目录，按下文给出的 `_test.go` 文件创建。`register.go` 在对应组件任务内登记 kind；生成 imports/catalog 随该任务更新，不拖到最后才让全量检查失效。

## Task 0：验证协议并冻结实施输入

**Files:** 创建协议验证记录，更新 spec 的验证结果与决策；不创建产品代码。

**Interfaces:** 输入为 spec 的 Provider/ModelSession、ModelEvent 和预算；输出为带版本、时间、脱敏事件轨迹的映射表，以及可实施的具体契约清单。

- [ ] 使用目标账号的官方语音 demo 验证：Ready、连续收音/播音、静音恢复、自然插话、显式取消、完整 FC 参数与结果回传；记录语音端点实际 model/voice/format。不使用视频 demo 替代。
- [ ] 记录自动插话与取消交叉时的 ResponseID/ActivityID 归属、工具等待窗口、原回复取消后 call_id 是否仍可回传、结果回传是否自动继续；不能仅凭事件名字推断。
- [ ] 判断预算45秒是否被实际服务支持。若不足，先修订预算与 UI 说明，再冻结契约；不得靠扩大 timeout 伪造支持。
- [ ] 补齐 spec 中尚无可用契约的磁盘余量预检：现有 filesystem.Service 只能读写/Stat 文件，不能报告物理可用空间。记录选用的受注入文件系统能力方案；若要新增具名容量能力，先展示必要性/通用性/兼容性及具体差异再确认。未解决前不得宣称实现了最小磁盘余量保护，也不得在 Agent 内直接 statfs 宿主机路径绕过边界。
- [ ] 将事实、推断、未提供的字段分列；为无可靠 InputActivity、无回复关联等情况写明 G0 不通过。模态用量缺失保留未知，不能用估算值补齐。
- [ ] 验证结果与契约差异评审后锁定一版基线；后续 Task 引用这一版，不重新猜测协议。

**验收：** 关键事件都有脱敏证据，阻塞项为零才放行公共契约实现。当前没有账号验证结果，本计划不把它标为通过。

## Task 1：公共契约、有身份绑定的通道与测试替身

**Files:** 上述 `cap/realtime`、`runtime/realtime/channels`、`testing/realtimetest`；测试 `runtime/realtime/channels/channels_test.go`。

**Interfaces:** 产出 spec 第3/4节的 `Provider.Open(ctx, OpenOptions) (ModelSession,error)`、ModelSession 全部方法、`IngressRegistry.Register(ctx, Registration) (PendingCall,error)`、`AgentRegistry.Claim(ctx, ClaimRequest) (ClaimedCall,error)` 与 Client.Send/Recv/Close。channels 构造为 `New() (*Registry,error)`，同一实例满足两个具名接口；不新增字符串服务查询。

- [ ] 先写 `TestClaimBindsIdentity`：相同 TurnID 但不同 Actor/Route/AgentID 均拒绝；首次正确认领成功，重复认领返回 already_claimed。
- [ ] 写 `TestLateDispatchCannotReviveCall`、`TestWithdrawVsClaim`、`TestFinishReleasesOnce`：pending 超时后 Claim 失败；claimed 后 Withdraw 仅发终止信号，Finish 才释放；所有关闭路径恰好释放一次。
- [ ] 运行 `go test -race -count=1 ./runtime/realtime/channels`，确认先失败；仅有 DTO 的 cap 文件不增加镜像字段测试。
- [ ] 实现所有事件的单 payload 约束、客户端缓冲所有权与上述生命周期；发送后不得修改共享 Data 切片。假模型/客户端通过屏障提供确定的乱序、阻塞与关闭，不依赖长 sleep。
- [ ] 相同命令通过；增加接口编译断言，并运行单元统一入口。审查后形成独立提交候选。

**验收：** 无法靠伪造 TurnID 取到他人连接；关闭竞态不泄露通道或提前退还配额；生产 PluginKit 可将同一 Registry 注入两个消费者。

## Task 2：先完成记录与合法历史投影

**Files:** `record.go`、`projection.go`；测试 `record_test.go`、`projection_test.go`；复用 testing/agenttest 的文件系统和 SessionStore。

**Interfaces:** 包内 `newRecorder(fs filesystem.Service, sess agentkit.Session, callID string, limits recordLimits) *recorder`；`appendMedia(ctx, direction realtime.MediaDirection, frame realtime.AudioFrame) (realtime.MediaRef,error)`；`markDelivery(ctx, ref realtime.MediaRef, state realtime.WriteState) error`。包内 `newProjection(sess agentkit.Session) *projection`、`submit(ctx, sourceSeq agentkit.EventSeq, msg agentkit.ModelMessage) error`。这些是实现细节，不新增 cap 接口。

- [ ] 写 `TestRecordBeforeSend`：模拟文件或 Session.Append 失败，后续网络发送次数必须为0；路径不能来自客户端；hash 与已保存字节一致。
- [ ] 写 `TestInterleavedRoundKeepsRealToolResult`：assistant 工具调用 → 新用户话 → 新回复 → 旧工具结果；DeriveMessages 中真实结果恰好一次，无 synthetic interrupted 替换，实时事件仍保留原始顺序。
- [ ] 写 `TestProjectionLimit32`、`TestPartialRoundCrashIsUnknown`：第33个待投影引用触发结束，不丢事实；半个 block 不被称为原子提交，不能触发工具重执行。
- [ ] 运行 `go test -race -count=1 ./runtime/agent/realtime` 确认失败；实现单 owner、有界引用缓冲、40ms媒体批次和 prepared/write_ok/write_failed/outcome_unknown 状态。
- [ ] 记录实际 instructions、schema、模型与音色快照；测试无凭据值进入日志。落实 G0 冻结的容量策略、67108864字节上限、写入失败和有界结束，不增加未经实现的 retentionDays。
- [ ] 相同命令与统一 unit 通过，提交候选只包含记录/投影及必要辅助类型。

**验收：** 能从媒体与事件复核模型实际可见输入；普通文本视图明确为配对重排投影；网络确认未知不被写成已处理。

## Task 3：豆包语音适配器与本地协议服务器

**Files:** `runtime/realtime/doubao`；测试 `provider_test.go`、`session_test.go`、`codec_test.go`；需要直接引用现有锁定 WS 库时修改 `go.mod` 的依赖归类，`go.sum` 仅在实际依赖解析变化时更新，不升级版本。

**Interfaces:** `New(Config, Deps) (*Provider,error)`，Deps 只有 credentials.Store；实现 Task1 的 Provider/ModelSession。kind 为 `realtime/doubao-seeduplex`。输入配置和映射以 G0 记录为准。

- [ ] 本地 WS 假服务器测试 `TestOpenWaitsForReady`、`TestMuteResume`、`TestActivityResponseMapping`、`TestToolResultMatchesCallID`；断言实际出站字段与 G0 脱敏 fixture 一致。
- [ ] 写 `TestCancelOldResponseDoesNotCancelNew`、`TestUnknownDeliveryDoesNotRetry`、`TestCloseUnblocksReadWrite`；旧 ID 不能取消新回复，写失败不自动重连，Close 并发幂等且解除阻塞。
- [ ] 运行 `go test -race -count=1 ./runtime/realtime/doubao` 确认失败；实现单 writer、ctx 截止、帧大小/格式/节奏检查与有类型事件转换。
- [ ] 认证、额度、协议和网络错误分开映射；未知关联事件关闭会话。构造时不拨外网，API key 从 credentials.Resolve 取得且不出现在错误/fixture中。
- [ ] 相同命令、imports/catalog生成检查及统一 unit 通过，形成适配器提交候选。

**验收：** 本地协议回归覆盖完整生命周期；协议测试不需要真实 key，不访问公网。它证明适配器实现，不替代真实服务验收。

## Task 4：实时 Agent 的语音、状态和关停闭环

**Files:** `runtime/agent/realtime/{config,agent,call,state,register}.go`；测试 `call_test.go`、`shutdown_test.go`。

**Interfaces:** `New(Config, Deps) (*Agent,error)`、`ID() agentkit.AgentID`、`SessionStore() agentkit.SessionStore`、`RunTurn(context.Context,agentkit.TurnInput) error`；Deps 与 spec 一致，tools 明确为 agentkit.ToolBatchRuntime。包内 `runCall(ctx context.Context, call realtime.ClaimedCall, input agentkit.TurnInput) error` 负责会话 owner。

- [ ] 用假 Client/Provider 写 `TestOneCallOneTurn`：多个模型回复仅产生一对 turn/start/end，ResponseEnded 不关闭通话，开始 marker 不进入用户历史。
- [ ] 写 `TestNoAudioBeforeReady`、`TestActivityInvalidatesPlaybackOnce`、`TestOnlyCurrentEpochPlays`：ready前拒绝媒体，自动插话和按钮重复触发只清一次旧epoch，晚到音频不播放。
- [ ] 写 `TestAudioQueue200MS`、`TestCallLimits`、`TestCancelAndShutdownJoinWorkers`：201ms积压有界失败；600秒/60秒空闲上限；5秒清理预算，读取/写入/worker退出后才释放Claim。
- [ ] 运行 `go test -race -count=1 ./runtime/agent/realtime` 确认失败；实现通话/回复两层状态、claim核验、已准备会话和根执行取消注册。
- [ ] 显式将 input.Emit 写回 ctx；通过 recorder 保存后才发送媒体；将客户端VAD推测和服务端InputActivity确认区分。加入现有telemetry的ready/首音/取消/记录耗时，不用音频或完整文本作指标标签。
- [ ] 相同命令及统一 unit 通过，形成不含真实Web入口的可测Agent提交候选。

**验收：** 离线可完成持续收音/播音、静音、插话和挂断；没有脱离owner的后台任务，不把清理超时描述为全部退出成功。

## Task 5：工具、审批、预算与副作用归属

**Files:** `tools.go`；测试 `tools_test.go`、`permission_test.go`；在Task4状态机中增加工具事件处理，不复制tools/runtime策略实现。

**Interfaces:** 消费 `ToolBatchRuntime.PreflightTool` 与 `RunToolBody`；包内 `runTool(ctx context.Context, call agentkit.ToolCall) (agentkit.ToolResult,error)`。状态机管理permit，子Identity沿用父RootTurnID，Session不变；不用要求独立history的NewChild。

- [ ] 写 `TestInterruptVsPermit`：对“先插话/先许可”两种确定顺序分别断言body调用0次/1次，审批完成和插话交叉不重复执行。
- [ ] 写 `TestApprovalActorAndDeadline`：认证发起人allow才能执行；deny、15秒超时、错误RequestID、过期回复、allow_all及参数改写均不能批准；口语“同意”无效。
- [ ] 写 `TestToolDuplicateAndUnknownDelivery`：同call_id同参数仅执行一次，不同参数为协议错误；执行后断网只记结果/交付未知，重开电话不重执行。
- [ ] 写 `TestToolBudget45Seconds`：排队5/审批15/body20/记录交付5共享总deadline；maxQueuedToolCalls=1，超限调用返回确定busy结果且历史配对；实时媒体读取不被审批阻塞。
- [ ] 写 `TestRunningToolSurvivesSpeechButStopsOnExplicitStop`：普通插话不终止已运行body，StopExecutionRequested仅取消指定本地调用，挂断取消所有本通话子执行；晚到结果不投新回复。补Task2完整Round端到端投影断言。
- [ ] 先运行 `go test -race -count=1 ./runtime/agent/realtime` 见失败；实现参数/schema校验、Preflight → owner许可屏障 → RunToolBody、去重账本与结果归属。
- [ ] 复用PrepareToolResultForStorage；结果落盘后SubmitToolResult，AbortTurn保持致命错误语义。相同定向测试与统一unit通过，形成工具闭环提交候选。

**验收：** 策略/审批没有被绕过；取消播音、取消回复和取消工具是三种明确操作；生成文本、实际执行和用户听到的内容分别可查。

## Task 6：HTTP/WS入口与真实Runner衔接

**Files:** `runtime/platform/realtimeweb`的server侧文件；测试 `platform_test.go`、`tickets_test.go`、`runner_test.go`。

**Interfaces:** `New(Config, Deps) (*Platform,error)`，实现spec中的既有Platform相关能力；Deps为IngressRegistry和credentials.Store。HTTP为`POST /realtime/v1/calls`与`GET /realtime/v1/connect?ticket=...`，ClientInput/Output沿用Task1。

- [ ] 写 `TestTicketSingleUseBoundToOrigin`、`TestOriginAndPayloadRejected`：票据30秒、单次消费、用户/Origin绑定；非法Origin/超大包/乱序或伪造身份拒绝；票据和密钥不进入access log。
- [ ] 写 `TestStartMarkerDispatchesAndClaims`：真实Runner/Loop处理Role=user空Content marker，沿用预分配TurnID；缺Role失败由测试明确覆盖，不能为了测试改Runner默认语义。
- [ ] 写 `TestPermissionReplyBypassesMediaAndToolWait`：permission/request带TurnID且返回原连接，按钮Reply沿Runner已有权限路径，不变成新普通user消息；满媒体队列时审批和挂断仍可通过。
- [ ] 写 `TestPendingLimitAndLateDispatch`：第5个电话立即拒绝，5秒claim超时后迟到调度不拨模型；claimed连接断开后配额直到清理完成才归还。
- [ ] 运行 `go test -race -count=1 ./runtime/platform/realtimeweb` 确认失败；实现自有mux/server、首次Receive监听、绑定错误回传、单socket writer和控制优先保留容量。
- [ ] 在回环地址使用真实HTTP/WS + 假Provider跑全链；关停hook仅cancel，等待归owner。相同测试与统一unit通过，形成入口提交候选。

**验收：** 服务端控制身份与路由；本地token调试模式不会被描述为已完成多用户认证；主执行链未被另起私有调度器替代。

## Task 7：浏览器采集、播放与审批界面

**Files:** ui三个静态文件与`ui.go`；server侧`ui_test.go`验证资源嵌入和不泄露凭据；浏览器测试采用项目执行时可用的标准浏览器工具，不先引入整套前端框架。

**Interfaces:** 浏览器只使用Task6两个HTTP端点和Task1媒体/agent_event协议；AudioWorklet与主页面消息含epoch、seq和采样位置，与服务器字段一致。

- [ ] 先定义浏览器可观察场景：未授权麦克风不得开始采集；拒绝/设备拔出/AudioContext suspended必须显示原因；断线后不得继续显示通话中。
- [ ] 实现用户点击开始后认证获取票据；token只在页面内存，不嵌入资源、不进入WS URL。active后才发送音频；重采样成确认的16k单声道S16LE，按20ms发送。
- [ ] 实现输出24k播放、单epoch队列、ClearPlayback立即清缓冲；本地VAD只作推测，停止与挂断为独立按钮。播放进度使用采样数，不把生成完成当作用户已听完。
- [ ] 实现字幕和审批allow/deny卡片；只有服务端permission/request创建可操作按钮，resolved/超时/插话撤销立即禁用旧卡片。
- [ ] 在受支持浏览器实际验证至少10次插话、静音恢复、设备拒绝、后台暂停和重开电话；记录浏览器/设备版本。可用时使用模拟音频做自动化，但不能仅靠静态HTML测试验收媒体。
- [ ] 运行`go test -count=1 ./runtime/platform/realtimeweb`及资源嵌入检查；浏览器场景通过后形成客户端提交候选。

**验收：** 用户可开始、说话、听回复、看字幕、审批、停工具和挂断；界面明确展示媒体正在记录及存储位置说明；没有视频入口。

## Task 8：独立preset、生产装配路径与回归

**Files:** `presets/realtime-voice.yaml`、`integration/realtime_voice_test.go`、生成文件和中英文索引/指南；普通`config.base.yaml`与文字preset不改。

**Interfaces:** instance id、config和Deps采用spec第8节经G0修订后的版本；使用`presettest.Load` / `MustBuildRunner`及`agenttest.Build`，不在测试里手写第二份装配容器。

- [ ] 写`TestIntegrationRealtimeVoiceAssembly`：L0+语音overlay经生产loader/build得到四个新kind，tools成功注入为ToolBatchRuntime；无有效key时按设计报错但构造阶段不拨外网。
- [ ] 写`TestIntegrationRealtimeVoiceTurnAndApproval`：真实Runner/Loop/WS和真实tools/runtime，假Provider；验收语音、ask策略、审批、插话、工具及history。测试只在内存graph覆盖provider/凭据/端口，不能覆盖掉待验的Runner或入口。
- [ ] 写`TestIntegrationRealtimeOverlayIsolation`：默认preset无四个新kind；两个overlay顺序交换时按既有整实例覆盖规则生效；缺依赖、错类型、负限额、预算冲突均失败；隔离测试工作区和进程环境。
- [ ] 先运行`bash scripts/test.sh integration`确认新增用例失败；创建可运行preset并更新用户操作、限制、环境变量和记录说明，移除model/voice占位值或通过必填配置显式传入已核实值。
- [ ] 用`go generate ./plugins/...`（先核对仓库当时的生成声明）或既有`go run ./scripts/gen-imports`更新`plugins/all.go`，用`go run ./scripts/gen-config-catalog`更新目录；解释kind数量与字段差异。每阶段若已有生成改动只确认新差异，不手工编辑生成文件。
- [ ] 运行`bash scripts/test.sh unit`、`bash scripts/test.sh integration`及`git diff --check`。unit已经包含import隔离、catalog freshness、vet和全量race，不额外无理由反复跑全量测试。

**验收：** G3全部通过，输出“离线实现和装配已测”；未执行Task9时必须保留云端未验证状态。

## Task 9：目标账号真实语音验收与交付记录

**Files:** `docs/guides/realtime-voice-validation.zh.md`。本任务不包含部署、PR合并、发布或视频。

**Interfaces:** 只用已构建语音preset与真实账号；记录build commit、模型版本、音色、配置摘要、浏览器/网络环境及开始时间，绝不记录密钥。

- [ ] 执行下面A1–A8全部场景，按通过/失败/未执行逐项记录证据；模拟测试不能填写为真实通过。
- [ ] 采集至少20次短对话首音样本、10次插话、一次完整10分钟通话，以及默认上限4通的跨会话隔离。并发/费用配额不足就记录未验项，不冒充通过。
- [ ] 初次记录首音p50/p95、服务端活动至发ClearPlayback、客户端收到ClearPlayback至停音、媒体记录耗时和用量；不在没有基线时编造首音SLA。建议浏览器收到ClearPlayback后100ms内清除旧队列作为工程验收目标，须记录实测，不能把它混为端到端插话延迟。
- [ ] 导出脱敏Session与媒体manifest样本，验证hash、实际发送结果、工具配对及unknown；不要求供应商隐藏状态可精确恢复。
- [ ] 汇总实现、离线测试、账号验证、提交/推送/合并/部署的独立状态。仅在全部必需场景通过后标记G4；性能基线和已知限制随文档交付。

## 最终验收矩阵

| 编号 | 场景 | 必须满足 | 主要归属 |
|---|---|---|---|
| A1 | 开始、多轮、静音恢复、挂断 | active后收音；一通电话一个turn、多个response；新电话不继承旧上下文 | 3/4/6/7/9 |
| A2 | 自动插话和重复取消 | 旧epoch清缓冲、晚到音频不播放、不误取消新回复；明确按钮/VAD/provider活动差别 | 3/4/7/9 |
| A3 | 工具成功、失败和审批 | 正确用户allow才执行；拒绝/超时/撤销/伪造回复不执行；工具结果按原call_id回传 | 5/6/9 |
| A4 | 工具运行期间插话/停止 | 普通插话不假装回滚；显式停止按执行归属取消；晚到结果不误投 | 4/5/9 |
| A5 | 断连与重复事件 | 不自动重连重放工具；未知结果明确；同call_id不重复副作用 | 1/3/5/9 |
| A6 | 容量、存储故障和关停 | 200ms队列/4通/64MiB/600秒有界；记录失败不发送；5秒清理预算与10秒Runner关停一致；不依赖hook顺序 | 1/2/4/6/8/9 |
| A7 | 隔离与历史 | 凭据不泄露；跨电话不串音/串审批；原始时序和合法配对投影都可查；未听到内容不算已听到 | 1/2/5/6/8/9 |
| A8 | 媒体设备与体验 | 拒绝授权/设备失效/后台暂停有明确状态；插话与首音有实测记录；无视频权限请求 | 7/9 |

A6的磁盘实际故障在可控测试环境注入，不在用户宿主机填满磁盘；真实账号阶段验证错误展示和停止行为，不以破坏性操作制造故障。

## 计划自检与当前状态

- 覆盖关系：spec的身份、Provider/Client契约、状态机、工具审批、媒体/投影、装配、观测与关停分别落入Task1、3、4、5、2、8、4/9；视频明确延后。
- 接口关系：Task1先定义所有公共类型，Task2–7不另造临时跨插件接口；只有named capability及既有ToolBatchRuntime。
- 验收关系：Review Focus五项均有归属测试；云端协议、离线逻辑与浏览器体验分开验收。
- G0尚未执行，真实协议细节和磁盘余量能力仍是实施前关卡；本计划不把未解决项写成已实现功能。
- 当前仅完成计划文档，不勾选任何实施任务；不因保存计划自动进入开发或要求用户现在选择执行方式。
