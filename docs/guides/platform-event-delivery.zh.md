# 最小平台事件投递

业务事件复用现有 `MessageEvent → inbox/Receive → Runner → Loop → Agent → Platform` 路径。事件正文进入 `Message.Content`，执行地址、会话和工作区仍由既有 envelope/rctx 解析。不新增事件总线、Handler 输出协议或 Agent 接口。

## Lark / Feishu 与 Slack

在相应平台实例的 config 中配置原生事件类型：

```yaml
platform.lark:
  config:
    eventRoutes:
      minutes.minute.generated_v1:
        agentId: meeting
      drive.file.created_v1: {}

platform.slack:
  config:
    eventRoutes:
      channel_archive:
        agentId: notifications
      channel_rename: {}
```

上面的实例名仅作示例，按实际实例 ID 合并。Agent 必须已在 Loop 中装配，`eventRoutes` 不创建 Agent，也不自动办理远端事件订阅/OAuth/权限。

- 配置 `agentId`：严格选择该 Agent，不被已有会话/用户/频道/global 绑定覆盖；目标不存在时报错，不回退。
- `{}`：启用事件投递，保留已有绑定、平台 Agent fallback 和 Loop 默认路由。
- 新事件以独立请求排队，不 steer 给当前运行的 Agent，也不因入站而撤销当前执行的待答审批。
- 新自动事件默认不等待人工输入/审批；`EventDelivery.AllowInteraction` 只能保留来源平台已有的交互能力，不能扩大权限。
- 有界来源队列接收与 Agent 执行是不同阶段；去重不等于持久化或 exactly-once。进程退出后已接收工作仍可能丢失，不自动重试业务副作用。

### Lark / Feishu

沿用原生事件解析、显式注入的入站策略、事件独立会话、DM 话题和根卡创建。新路由由 `eventRoutes` 显式开启，不受聊天消息的 `groupOnly`、`allowFrom`、`allowChat` 过滤。需要额外业务过滤时，可复用已有 `ingress.Policy` 的事件扩展点；并行 `eventHandlers` 不构成 Agent 转发的前置过滤。当前仍要求已知 chat 或用户目标，没有地址时不猜测私聊接收人。

旧 `forwardEventsToAgent`、`eventHandlers` 保留原行为；新的 Agent 转发规则不能与旧转发列表重复。内置消息、撤回、卡片回调、Bot 菜单等原生控制事件不能作为新路由再次注册。Handler 订阅本身仍可以与允许的自定义事件转发共存。

### Slack

只有明确配置的业务类型进入新路径；`message`、`app_mention`、`assistant_thread_started` 继续走现有内置逻辑。审批、slash 和交互回调不改道。

从认证后的 Socket Mode 原生 payload 提取 channel（字符串或带 id 的对象），当前没有 channel 的事件不投递。新路由由 `eventRoutes` 显式开启，不受聊天消息的 `allowFrom`、`allowChannels` 或 Bot/自身来源过滤；原始业务 payload 仍保留，供事件扩展按需处理。SDK 尚未识别的类型可从其 `ErrorBadMessage` 提供的原始 Socket Mode 封包中按配置解析，不增加 HTTP 入口，也不修改 SDK 全局注册表。模型正文仅包含内层事件，不包含外层 verification token。

业务事件在来源队列接收后请求 ACK；实际 ACK 发送由 SDK 管理，不能等同于 inbox 已接收或 Agent 已执行。普通事件原有 ACK 行为保持不变。

## Taskloom

```yaml
platform.taskloom:
  config:
    agentId: worker
```

只新增可选 AgentKit `agentId`。配置非空时，为任务唤醒标记 `task.ready` 并严格排队到指定 Agent；未配置时保留现有绑定、默认路由与 steer 行为。轮询、cursor、inbox 状态核对、自写入过滤和重同步保持原状。多实例使用既有平台实例 setter 传递身份。

Taskloom `Send` 继续只记录执行结果；任务写入仍通过 Agent 的 Taskloom 工具。echo Agent 的文本输出不会自动成为任务评论。本改动不新增 echo Agent。

## 已确认公共约定

`cap/ingress.MetadataEventDelivery`（`eventDelivery`）在 `Envelope.Metadata` 中保存 `EventDelivery`：

| 字段 | 语义 |
|---|---|
| type | 必填原生或领域事件类型 |
| id | 可选来源事件 ID；Taskloom 唤醒不伪造 ID |
| explicitAgent | true 时 Envelope.AgentID 必须非空且具有权威性 |
| allowInteraction | 默认 false；true 仍受来源平台能力限制 |

标记仅由可信适配器生成，不从外部 payload 同名字段复制。标记支持进程内 typed 值与 JSON 恢复的对象；存在但畸形时拒绝路由。已有 metadata 不被写入 helper 原地修改。

无标记的旧输入保留现有行为。事件正文经现有 Agent/Session 路径记录；metadata 不保存第二份完整原始事件。
