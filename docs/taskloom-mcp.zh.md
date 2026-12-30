# Taskloom 多账号 MCP

[Taskloom preset](../presets/taskloom.yaml) 已通过 `mcp.default.deps.sessionMCP` 注入 `platform.default`。单账号只需设置 `TASKLOOM_AUTHORIZATION`（完整的 `Bearer …`）和可选的 `TASKLOOM_API_URL`（API 根路径，例如 `http://127.0.0.1:8899/v1`）。无需在 `mcp.json` 再写一次凭据。

## 同一个 Agent 接两个账号

在环境中设置 `TASKLOOM_WORK_KEY`、`TASKLOOM_PERSONAL_KEY`，值都带 `Bearer ` 前缀。将以下内容保存为 `accounts.yaml`，按需调整两个地址。两者可以完全相同。

```yaml
platform.default:
  use: platform/multiplex
  deps:
    platforms: [platform.work, platform.personal]

platform.work:
  use: platform/taskloom
  config:
    baseUrl: http://127.0.0.1:8899/v1
    authorizationEnv: TASKLOOM_WORK_KEY

platform.personal:
  use: platform/taskloom
  config:
    baseUrl: http://127.0.0.1:8899/v1
    authorizationEnv: TASKLOOM_PERSONAL_KEY
```

```sh
go run ./cmd/agent -config presets/taskloom.yaml,accounts.yaml
```

沿用原 preset 的模型配置。其他 preset 可按以下方式把实际接收消息的平台注入 `tool/mcp`。该平台须提供已有的 `cap/acp.SessionMCPProvider` 能力，支持直接接入 Taskloom 或通过 multiplex 接入。

```yaml
mcp.default:
  deps:
    sessionMCP: platform.default
```

## 账号与路由

- 只维护 `deps.platforms`。Runner 启动时从 PluginKit 构建结果取得具名平台 ID，去掉 `platform.` 前缀后作为路由和会话标识。例如 `platform.work` 对应 `work`。调换顺序或裁剪其他账号不会改变该标识。重命名会切换会话命名空间。多账号请使用具名引用，匿名内联平台仍按位置自动编号。
- 任务会话和工作区按 API 地址、平台实例、租户、Agent 主体及任务 ID 隔离。首次升级会启用新会话，旧会话没有身份摘要，不能继续获取该实例的 MCP 凭据。恢复日志沿用原来的账号标识。替换同一主体的凭据不改变会话标识。
- 单账号仍用 `/task`。多个账号提供同名命令时，沿用命令注册器的插件实例后缀，示例为 `/task_platform.work` 和 `/task_platform.personal`。共享入口应限制命令权限。
- Taskloom 消息在该 MCP 节点只发现来源账号的工具，地址为 `baseUrl` 去掉尾部斜杠后追加 `/mcp`。原有 `mcp.json` 中的其他服务也不会在该节点对 Taskloom 消息开放。其他来源继续使用文件配置。未启用绑定的 MCP 节点行为不变。
- 工具前缀仍为 `taskloom__`。每个实例单独发现工具并缓存连接。缺失凭据会阻止启动，未知实例、认证失败和跨实例复用旧工具均不会切换账号。轮换凭据后重启进程。
- ACP 使用 `acp/session-mcp-tools` 的 `deps.runtime` 接入同一工具运行时，保留当前 turn 的路由。外部客户端自行配置的 MCP 不受该路由管理，应避免重复挂载。

## Agent 角色说明

AgentDock 通过 `profileMetadataKey` 接收认证主体的角色资料，写入工作目录后移除临时字段。角色不拼入消息。首次派发任务时复用任务详情，附带目标、验收标准（各最多 1200 字）及符合过滤条件的最新一条动态。后续消息不重复目标和验收标准。恢复日志只记录派发标记，不保存摘要正文。实时状态、操作权限和完整内容以 MCP read_task 为准。

任务推送只附最新一条动态，标明任务内连续编号（旧服务标明全局序号）。已推送、自身或创建动态不附带，也不回填更早内容。跳号不触发补读。恢复日志仅记录去重序号。仅进度更新的 execution.open 不打断正在处理的回合。请勿在角色和任务正文中填写凭据。

### 中断与提醒恢复

配置了 `stateDir` 时，适配器在收到回合结束事件时同步保存结果，断网期间也能记录。进程退出后仍未确认结束的回合会标记为 `interrupted`。只有收到新的、服务端授权的 `task.reminder` 且当前待办仍为 `ForMe` 时，才自动恢复该任务。恢复会要求先核对既有操作。升级时对旧版跳过的提醒按任务及原序号重新鉴权，不回退全局游标。普通变化、过期提醒和已处理的提醒不触发这条恢复路径。单实例运行仍无法保证外部操作恰好执行一次。

同一回合的结束和错误通知共用一次失败计数。暂时性错误最多自动重试三次，分别等待 10 秒、1 分钟和 5 分钟，每次恢复前重新检查待办。认证失败和 ACP 明确返回的 `cyberPolicy` 拒绝会停止自动重试。待验收结果依赖其他任务时，验收人可在支持该能力的 Taskloom 上用 `wait` 传入当前 `result_id` 和依赖 ID，结束本轮。依赖释放后重新核验结果。

### 宿主提供的 ACP 运行偏好

agent/acp-remote 可注入 preferences 依赖，接口见 cap/acp/preferences.go。宿主按认证后的 Agent 身份查询，版本 0 保留原配置。非零版本在新建和恢复时应用，显式模型未指定强度时使用该模型自身默认值。运行偏好不写入全局命令默认值。切换版本时不复用旧版 ACP 会话绑定。已确认或失败的选项通过 ObservePreferences 返回，反馈失败不重跑模型。

宿主可调用 ACP Runtime 的 InspectPreferences 预检配置。预检创建独立、无 MCP 的临时会话，读取可选项并验证显式值，不发送模型提示，不修改聊天会话。宿主应设置超时并限制并发，失败时仍可返回已发现的选项。
