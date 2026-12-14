# platform/taskloom：未交付任务自动续跑

状态：已确认并实现（2026-12-13，按推荐：默认开启，120 秒、无进展 3 次暂停、连续 20 轮暂停）。实现见 `runtime/platform/taskloom/continue.go`

## 1. 问题

`platform/taskloom` 只在两种情况下唤醒 Agent：

1. 任务进入 Agent 的待办。包括进程启动时，会对待办整体各唤醒一次。
2. 有别人往任务里写了新 commit。Agent 自己写的不算。

turn 结束时，`Send` 只打日志。如果 Agent 发了一条进展、结束了 turn，却没有提交结果，任务仍在它的待办里，但不会再有人唤醒它。只能等下次进程重启。

2026-12-13 在本机 AgentDock 上真实发生过：

- GoChainKit「分片 03」14:16 写了「实现和测试都已完成，正在跑 make ci」，之后再无动静。
- 「分片 02」23:05 发完实测进展后结束 turn，留下 21 个节点进程。

两个任务都要等用户手动重启 AgentDock 才继续。用户的期望是：任务没做完，Agent 就持续推进、持续更新状态。

## 2. 现有能力为什么不够

- **`hook/turn-continue`**：只在单个 turn 内续跑 segment，依据是 `OnTurnStopping` 和本地 todo/finish 事件。ACP 远端 Agent（`agent/acp-remote`，AgentDock 用的 Claude/Codex）的 turn 由远端自己结束，不经过这个钩子。它也看不到 Taskloom 的任务事实。
- **`platform/timer`、`schedule`**：按固定时间触发，不知道哪个任务在等 Agent，也不知道上一轮有没有进展。
- **重启**：能唤醒，但这是运维动作，不是机制。

「任务还在不在等 Agent」是 Taskloom 推导出的事实，适配器已经在读它（`GET /tasks?mine=true` 的 `ForMe`/`NextActor`）。所以续跑放在适配器里，改动最小，也不需要新的公共契约。

## 3. 方案

### 3.1 触发条件

适配器在收到某个任务 turn 的 `EventTurnEnd` 后，为它安排一次续跑检查。到点时同时满足以下条件才唤醒：

1. 这个任务当前没有正在进行或排队的 turn。
2. 待办里这一行仍是 `ForMe`。Taskloom 的推导已经排除了这些情况：
   - 已提交、等待验收：`NextActor=reviewer`；
   - Agent 提了问题在等人回答：`NextActor=addressee`，而回答人不是它；
   - 在等必需子任务：`NextActor` 为空；
   - 任务已取消或已转交。

   适配器不另写业务规则。
3. 这个任务没有处在已停止续跑的状态（见 3.3）。

这个 turn 如果是被取消的（`TurnEndData.Cancelled`，例如有人发了 /stop），不安排续跑，等下一次正常唤醒。turn 失败（`Failed`）和正常结束一样安排续跑，但算作「无进展」。

### 3.2 间隔与退避

- 第一次续跑在 turn 结束后 `continueAfterSeconds` 秒检查，默认 120 秒。留出这段时间，是给这一轮自己启动的后台进程（构建、压测）跑完，也给人看到进展后插话。
- 每次续跑前，读取上次唤醒后的新 commit：
  - **有 Agent 自己推进任务的新 commit**，算「有进展」：无进展计数清零，间隔恢复为 `continueAfterSeconds`。推进任务指提问、提交结果等非评论 commit，或带文件、链接的评论。
  - **没有**，算「无进展」：计数加 1，间隔翻倍，上限 `maxBackoffSeconds` 与 30 分钟两者取大。只有文字的评论（如「仍在等待」）也算无进展，否则被阻塞的任务每轮写一句等待就能一直续跑到轮数上限（2026-12-14 补充）。
  - 有别人的新 commit 时，走现有的正常唤醒路径，同样清零。

### 3.3 防空转

- **连续无进展**达到 `continueMaxIdle` 次（默认 3）：停止自动续跑，日志记一条 `taskloom continue paused`。
- **连续自动续跑总次数**达到 `continueMaxRounds` 次（默认 20）：同样停止。这个上限防的是 Agent 每轮都有真实进展却一直做不完；只写「仍在等待」的空转已由上一条在 3 次后暂停。
- 停止后，有人写入、任务重新进入待办或进程重启，都会解除停止并清零计数。

### 3.4 续跑提示

续跑唤醒的文字和首次唤醒不同，要让 Agent 知道这是续跑，而不是新任务。示例：

> [Taskloom] 任务 X「标题」上一轮执行已结束，但它仍在等你处理（你的角色：assignee），且还没有提交结果。这是自动续跑（第 n 次）。
> 先 `read_task` 核对你自己写过的进展，以及上一轮留下的后台进程和产物，再做下一步；完成就提交结果。
> 如果被卡住（等别人的决定、权限、外部服务或别的任务），用 ask 向能解决的人提问，说明卡在哪、需要对方做什么；提问后会等对方回答再继续。
> 如果只是在等自己启动的后台进程跑完、暂时没有事可做，不要写「仍在等待」之类的进展评论，直接调用 finish。只有文字的评论不算进展，连续几轮没有进展会暂停自动续跑，直到有人回复或任务状态变化。

被卡住时提问是续跑的正常出口：提问后任务的下一处理人变成被问的人，不再等 Agent，续跑自然停止，对方回答后正常唤醒。

### 3.5 实现位置与约束

全部改动都在 `runtime/platform/taskloom`，不改根包和 `cap/*`。

- **`taskState` 新增**：`running`（已发出唤醒、尚未收到 turn end）、`dueAt`、`idle`、`rounds`、`stopped`、续跑基线 `seenAtWake`。只放内存；重启后由现有的「启动时唤醒整个待办」接管。
- **`Send` 与 `Receive` 的同步**：`Send` 在 runner 的 goroutine 里调用，`Receive` 在拉取循环里。`Send` 只用 `rctx.RouteTargetFromRoute(out.Route).ChannelID` 解析出任务 ID，在一把小锁下把它记进 `ended` 表；`Receive` 每轮取走这张表后再处理。适配器仍然不起 goroutine，计时就在 `Receive` 已有的轮询节拍里完成，时钟可注入以便测试。
- **请求开销**：
  - 到点的任务合并成一次 `GET /tasks?mine=true`；
  - 每个仍需唤醒的任务读一次时间线增量，复用 `commitsAfter`；
  - 没有到点的任务不发请求。
- **steer**：同一任务已有唤醒在排队或 turn 正在进行时，不追加续跑，避免和现有的折叠逻辑重复。
- **配置**：`Config` 新增三个字段，都是插件配置，不是公共契约，需要重新生成 `docs/config-catalog.zh.md`：
  - `continueAfterSeconds`：默认 120；设为 `-1` 关闭续跑。
  - `continueMaxIdle`：默认 3。
  - `continueMaxRounds`：默认 20。

## 4. 兼容性

- **默认开启**。不改配置的部署升级后，未交付的任务会被续跑。这正是这个平台的目的，但会增加模型调用：最坏情况下每个任务连续 3 次无进展就停，有进展时最多连续 20 轮。不想要可以设 `continueAfterSeconds: -1`。
- **已有行为不变**：首次唤醒、他人写入唤醒、steer、启动时整体唤醒、退避、游标重同步。
- **Taskloom 侧**：不需要改。只依赖已有的 `ForMe`/`NextActor` 推导和时间线读取。
- **AgentDock 侧**：升级 AgentKit 版本即可。如需调整默认值，在平台 settings 里加上述字段。

## 5. 验证

单元测试使用 `platform_test.go` 现有的 fake Taskloom，并注入时钟：

1. turn 正常结束、任务仍 `ForMe`、到点：续跑唤醒一次，文字是续跑提示。
2. 任务已提交（`ForMe=false`）、问题在等人、在等子任务：不续跑。
3. 有进展时间隔复位；无进展时间隔翻倍，达到 `continueMaxIdle` 后停止。别人写入后解除停止。
4. 达到 `continueMaxRounds` 后停止。
5. turn 被取消：不续跑。turn 失败：按无进展续跑。
6. turn 正在进行或已有唤醒排队时：不重复唤醒。
7. `continueAfterSeconds: -1`：行为与现在完全一致。
8. `Send` 与 `Receive` 并发：用 `-race` 跑。

运行 `scripts/test.sh unit`。另在本机 AgentDock 升级后实测：观察一个 Agent 写完进展就结束 turn 的任务，看它是否在 2 分钟后被续跑，以及一个在等外部条件的任务，是否在 3 次无进展后停止。

## 6. 已决定

2026-12-13 用户确认按推荐实现：默认开启；首次间隔 120 秒，无进展 3 次暂停，连续 20 轮暂停；续跑提示按 3.4。
2026-12-14 用户确认：被阻塞时提示 Agent 用 ask 提问；只有文字的评论不算进展。

实现补充：AgentDock 等宿主可能给会话加前缀（实测 turn end 的 channel 形如 `<scope>-<任务 ID>`），所以适配器把 turn end 对应到任务时，也认以 `-<任务 ID>` 或 `:<任务 ID>` 结尾的 channel；对应不上时记一条 WARN。
