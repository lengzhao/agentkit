# 最小事件投递实现计划

依据：本聊天中用户已确认的最小方案。现有 MessageEvent / Envelope.AgentID / inbox / Runner / Loop 保持为唯一执行路径。

## 已授权公共契约
新增 cap/ingress.EventDelivery（Type、ID、ExplicitAgent、AllowInteraction）及固定 metadata key。显式目标严格命中；无显式目标保留既有绑定与默认路由。新事件独立排队且默认不等待人工交互；旧路径无标记时保持原行为。不增加其他根包/cap 契约。

## 任务
- [x] 先补 Runner 绑定覆盖、busy steer、未知/空目标、权限和旧路径兼容测试，再实现标记读取/写入与最小路由调整。
- [x] Lark/Feishu eventRoutes：原生订阅/Handler/DM 话题保持；新规则冲突校验、真实入队错误、marker 与可选 Agent。
- [x] Slack eventRoutes：匹配原生业务事件，用现有去重/有界队列/inbox；已知 channel 路由，内置消息不双投，生命周期绑定。
- [x] Taskloom 可选 agentId：显式时标记及排队；未配置保留原有行为；复用实例身份 setter，保留只读与无 Bot 写入。
- [x] 更新指南与配置目录；定向 race、scripts/test.sh unit 与 integration。
- [x] 独立代码审查并修复实质问题。

## 验证结果
- 定向 race：Runner、ingress、Feishu、Slack、Taskloom 全部通过。
- `bash scripts/test.sh unit`：插件 import 隔离、配置目录 freshness、go vet、全量 unit/smoke race 通过。
- `bash scripts/test.sh integration`：全部通过（包含三个平台及 Feishu 别名的生产 PluginKit 配置装配）。
- 独立静态审查未发现可确认的实质缺陷；`git diff --check` 通过。
- 尚未连接真实 Lark、Slack、Taskloom 服务进行端到端验证；来源队列为进程内接收，不提供持久化重放保证。

## 约束
- 不实现 echo Agent，不新增总线、Handler 体系、通用投递接口或持久化重放。
- 新 eventRoutes 只投递有确定原生路由的事件；不猜测私聊目标。
- 旧 eventHandlers / forwardEventsToAgent / 普通消息路由保持兼容。
- 实现起点为 31bf880（前一轮 PR #48，现已合并）；用户已于本轮授权提交、推送并创建以 main 为目标的 PR，合并不在本轮范围内。

## 2026-12-07 审查修正
- 当时为新 Lark `eventRoutes` 增加 `groupOnly` 检查；此项已由下述事件边界调整取代。
- 流式卡片按当前 message 是否收到正文 delta 决定 message/end fallback，避免前文累计内容导致后续正文丢失，同时防止工具分段后重复追加正文。
- Runner 入站只解析一次 EventDelivery，Agent 选择、排队和权限复用已校验结果；畸形标记在执行前拒绝。
- 两处缺陷的永久回归测试先失败、修复后通过；完整 `bash scripts/test.sh unit`（含 race）和 `bash scripts/test.sh integration` 均通过，独立复审未发现新增实质问题。

## 2026-12-07 事件边界调整
- 按用户澄清，新 `eventRoutes` 显式启用即进入事件链；移除 Lark 的 groupOnly/allowFrom/allowChat，以及 Slack 的 allowFrom/allowChannels/Bot/自身来源隐式过滤。
- 删除 Slack 仅为事件频道过滤增加的上下文查询辅助代码；普通消息与旧转发行为保留。
- 保留 Lark 已有显式 ingress.Policy 扩展点；不新增 Handler 输出协议、无地址执行或公共字段。
- 同步回归测试与指南；定向 Lark/Slack 测试、完整 unit（含 race）通过，独立复审未发现实质问题。
- integration 首次在 TestIntegrationWorkerThreePromptTasks 等待 Runner 退出时挂起，打印栈后结束；逐项输出完整重跑及标准脚本完整重跑均通过。该偶发等待原因未查明；原日志 /tmp/agentkit-event-boundary-integration.log，重跑日志 /tmp/agentkit-event-boundary-integration-rerun.log。
