# ACP CLI 远程登录设计（首期：Codex）

日期：2026-12-10　状态：待评审

## 1. 背景与目标

`agent/acp-remote` 驱动 `codex-acp`、`claude-agent-acp` 等 ACP 子进程，它们依赖底层 CLI 的登录态（如 `~/.codex/auth.json`）。agentkit 常运行在服务器或后台服务中，用户没有那台机器的终端。preset 现有提示让用户执行 `/sh codex login`，但浏览器回调落在服务器的 `127.0.0.1:1455`，而 `/sh` 会阻塞到命令结束才返回输出，设备码流程也走不通。

目标：用户在聊天里执行一条命令，拿到授权链接和一次性码，在**自己的设备**上完成登录；服务端 CLI 写入凭据，下一轮 ACP 对话直接可用。

不可省的只有三件事：

1. 在 ACP 的运行环境里执行 CLI 自带的登录命令；
2. 把它的输出（链接、码）返回给用户；
3. 登录完成后，下一轮对话读到新凭据。

### 范围

- **首期**：Codex 设备码登录（`codex login --device-auth`）。
- **二期**：Claude（`claude auth login --claudeai`，需要把授权码回填到 stdin），复用同一机制，见 §7。
- **方案 3（凭据直填）**：Codex API key 继续用现有 `env: CODEX_API_KEY` 配置，不新增命令（避免 key 留在聊天记录里）。

### 非目标

- 不做 ACP `authMethods` / `terminal` auth 协议支持。
- 不做登录完成的主动推送（需要投递契约，单独评审）。
- 不新增或修改根包 `agentkit` 与 `cap/*` 的任何契约。
- 不给 shell 工具加通用后台执行能力。

### 反目标

- 登录写入的位置与 ACP 读取的位置不一致（登录成功，turn 仍认证失败）。
- 登录进程脱离生命周期（服务关闭后残留，或无限期等待）。
- 一次性码、授权码写进日志、Session 记录或模型上下文。

## 2. 方案

| 方案 | 取舍 |
|---|---|
| 照搬 mia：按 provider 解析输出、链接白名单、错误码枚举、独立 `runtime/clilogin` 驱动 | mia 的严格校验针对「中心服务转发不受信节点的输出」；agentkit 进程本身就是节点、登录命令由部署方配置，这层校验没有对象，且每加一个 CLI 都要写解析器 |
| **通用登录命令运行器（选定）** | acpremote 内执行配置的 `loginCommand`，透传输出，后台等待退出；Codex、Claude、其他 CLI 都只是配置 |
| shell 通用后台模式 | 扩展 shell 能力面更大，且 shell 的环境不一定与 ACP 一致 |

参考：`~/code/mia/mia-agent-teams/src/node-agent/codex-device-login.mjs`、`claude-login.mjs`。借鉴其流程（设备码 / 粘贴码、登录进程只在所属环境中运行、超时与取消），不照搬其输出校验。

## 3. 用户体验

每个配置了 `loginCommand` 的 acp-remote 实例贡献一条命令 `acp-<id>-login`（`<id>` 为配置中的 agent `id`，小写），例如 `id: codex` → `/acp-codex-login`。

```
/acp-codex-login           开始登录；已有进行中的登录则终止它并重新开始
/acp-codex-login status    后台登录进程状态：运行中 / 已退出(退出码) + 最后几行输出
```

开始登录的返回：登录进程的输出（去 ANSI、限长），收集到出现第一个 URL、满 30 秒或进程退出为止，末尾附一行：

```
完成授权后直接继续对话；可用 /acp-codex-login status 查看进度。
```

ACP 认证失败（-32000）时，`authHintForError` 默认提示追加 `可执行 /acp-<id>-login 远程登录`（仅当该实例配置了 `loginCommand`）。preset 中旧的 `/sh codex login` 提示改为新命令。

## 4. 配置

acp-remote `Config` 新增一个字段（插件私有配置，非 `cap/*` 契约）：

```yaml
agent.codex.default:
  config:
    id: codex
    command: [npx, -y, "@agentclientprotocol/codex-acp"]
    loginCommand: [codex, login, --device-auth]   # 空 = 不贡献登录命令
    env:
      CODEX_HOME: /path/in/acp/env/.codex          # 可选；不设则用 CLI 默认位置
```

- **身份范围**：默认不设 `CODEX_HOME`，CLI 使用 `$HOME/.codex`。需要指定位置时，在现有 `env` 里配置 `CODEX_HOME`，登录命令与 ACP 子进程同时生效。路径按 ACP 运行环境（含沙箱内）理解，目录需预先存在。
  - 未启用沙箱：`$HOME` 为 agentkit 进程用户家目录，全局共用一份。
  - 启用沙箱、默认 `homeRef: "."`：`$HOME` 为租户根，每租户一份；要全局一份则配置 `homeRef: host`。
  - 租户隔离只由沙箱保证；未启用沙箱时不构成隔离，多租户部署必须启用沙箱。
- **preset**：内置 codex 实例默认配置 `loginCommand: [codex, login, --device-auth]`；未启用沙箱时凭据全体用户共用，命令（含 `status`）仅 `commands.config.admins` 中的管理员可执行，未配置管理员则无人可执行；启用沙箱后每个租户各自登录。
- 超时为固定常量 15 分钟，不提供配置项。

## 5. 实现

全部在 `plugins/agent/acpremote`，新增 `login.go`，不新建包、不引入接口。

- **同环境运行（核心规则）**：把现有构造 ACP 子进程 env 与 `Deps.Sandbox.WrapArgv` 包装的逻辑提成内部函数，ACP 子进程和登录命令共用：同一份 `env`、同一个沙箱包装、同一个 `HOME`、同一个工作目录解析。登录写入位置因此必然是 ACP 读取位置。
- **后台进程管理**：Runtime 内一张按租户（执行身份）区分的 map，每个键至多一个登录进程，记录状态、退出码、输出尾部（上限 64 KiB）。
  - 父 context 为 `processCtx`，`ShutdownHooks` 中取消；15 分钟超时后终止进程组。
  - 重复开始时先终止旧进程再启动新进程。
  - 进程重启后状态丢失，属预期（不持久化）。
- **命令**：`loginCommand` 非空时 `Commands()` 额外返回 `loginCommand` 命令；实现 `CommandLogSanitizer`（参数全部脱敏，为二期回填授权码准备）。
- **凭据生效**：preset 默认 `releaseSubprocessAfterTurn: true`，每轮重建子进程，无需处理。使用连接池的配置需先实测 codex-acp 在 `session/new` 时是否重读 `auth.json`：重读则不做任何处理；不重读则在登录进程以 0 退出时递增一个代际计数，`bridge_conn.go` 复用连接的条件中加入代际比较（与现有 `epoch` 同理）。
- **找不到 CLI**：登录命令启动失败时返回明确提示（安装 codex，或调整 `loginCommand`）。

## 6. 安全与运行时不变量

- 命令输出只返回给执行者，不写日志；命令参数经 sanitizer 脱敏；构建者需确认 slash 分发路径不写 Session 记录、不进入模型上下文，并加测试。
- 后台登录不会让任何 turn 等待人工交互：turn 遇到认证失败照常报错并附提示。
- 登录命令只在 ACP 同等的沙箱视图中运行，不获得额外文件或环境访问。

## 7. 二期：Claude（只约束扩展点）

- `loginCommand: [env, BROWSER=/usr/bin/true, claude, auth, login, --claudeai]`：输出中的 claude.ai 链接按同一机制返回。
- `/acp-claude-login <授权码>`：有进行中的登录时，把参数写入其 stdin（一次），而不是重新开始。sanitizer 已覆盖。
- macOS 无钥匙串环境的 `security` 替身（见 mia `claude-login.mjs`）届时评估；Linux 服务器不需要。
- `setup-token` 兜底沿用 `env: CLAUDE_CODE_OAUTH_TOKEN`。

## 8. 验证

- 用假登录脚本覆盖：输出含 URL 时立即返回、30 秒无 URL 时返回已有输出、进程立即退出、重复开始终止旧进程、15 分钟超时、Shutdown 取消、`status` 各状态。
- 登录命令与 ACP 子进程使用同一 env 与同一沙箱包装（假 Sandbox 断言）；未配置 `loginCommand` 时不贡献命令；认证失败提示含新命令。
- 配置：`go run ./scripts/gen-config-catalog`、preset golden（新增 `loginCommand`、改 authHint）差异可解释。
- `scripts/test.sh unit` + `integration`；Linux `sysint` 验证 bwrap 下登录写入的凭据对 ACP 子进程可见；真实环境用 codex-cli 0.175.0 手工走一遍。
- 实测并记录：codex-acp 是否重读 `auth.json`（决定 §5 代际计数）、`codex login --device-auth` 实际输出、`CODEX_HOME` 目录不存在时的表现。

### 实测记录（2026-12-10，codex-cli 0.175.0，macOS）

- `codex login --device-auth` 输出：先打印链接 `https://auth.openai.com/codex/device`，**之后几行**才是一次性码（`XXXX-XXXXX`，15 分钟有效），带 ANSI 颜色。因此实现看到 URL 后再收集 1 秒输出（`loginSettle`），保证码一起返回。
- `CODEX_HOME` 指向不存在的目录：codex 报 `CODEX_HOME points to "...", but that path does not exist` 并退出，命令原样返回该输出。
- 待用户协助：浏览器完成授权的端到端流程，以及连接池模式下 codex-acp 是否在登录后重读 `auth.json`（决定 §5 的代际计数）。

## 9. 留给实现者

- `login.go` 内部结构与函数划分。
- 返回文本与提示文案。
- 「按租户区分」使用的具体键（沿用 rctx/envelope 中既有的执行身份，不另造 ID）。
