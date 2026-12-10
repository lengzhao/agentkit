# ACP CLI 远程登录 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** acp-remote 实例配置 `loginCommand` 后贡献 `/acp-<id>-login`，在与 ACP 子进程相同的环境与沙箱中后台运行 CLI 登录命令，把链接/码返回给用户。

**Architecture:** 全部在 `plugins/agent/acpremote`。先把 ACP 子进程的 cwd 解析与 `exec.Cmd` 构造提成共用函数（Task 1），再加后台登录进程管理器（Task 2），然后接入命令、配置与认证提示（Task 3），最后改 preset/文档（Task 4）并实测决定是否需要连接代际（Task 5）。

**Tech Stack:** Go，`os/exec`，`github.com/coder/acp-go-sdk`，`testing/agenttest.RecordingSandbox`。

**Spec:** `docs/superpowers/specs/2026-12-10-acp-cli-login-design.md`

## Global Constraints

- 不修改根包 `agentkit` 与 `cap/*` 的任何契约；新增内容只在 `plugins/agent/acpremote` 与配置/文档。
- 不新建包、不新增接口类型。
- 新配置字段：`LoginCommand []string \`json:"loginCommand,omitempty"\``；为空时不贡献命令。
- 命令名：`"acp-" + strings.ToLower(string(id)) + "-login"`；用法只有 `<空>`（开始/重新开始）与 `status`。
- 常量：登录超时 `15 * time.Minute`；开始命令等待输出 `30 * time.Second`；输出尾部上限 `64 << 10` 字节。
- 登录命令与 ACP 子进程共用：同一 `cfg.Env`（经 `commandEnv`）、同一 `sandbox.WrapArgv`、同一 cwd 解析、进程组。
- 输出、参数不写日志；命令不读写 Session。
- 提交步骤仅在用户同意提交后执行。

## Review Focus

1. 登录 CLI 未安装（启动失败）→ 返回含「安装或调整 loginCommand」的错误，而不是裸 `exec` 错误。测试在 Task 3。
2. URL 分两次写出（跨 read chunk）→ 仍识别到 URL 并立即返回。测试在 Task 2。
3. 两个租户同时登录 → 互不终止对方进程。测试在 Task 2（两个 key）。
4. 登录进程输出远超 64 KiB → 内存与返回文本都被限长。测试在 Task 2。
5. 服务关闭时有人正在等待「开始」命令返回 → 立即返回，子进程被终止。测试在 Task 2。

---

### Task 1: 共用 ACP 进程构造

**Files:**
- Modify: `plugins/agent/acpremote/bridge.go:207-227`（`resolveCwd`）
- Modify: `plugins/agent/acpremote/bridge_conn.go:220-236`（`connectSubprocess` 中 wrap 与 cmd 构造）
- Test: `plugins/agent/acpremote/sandbox_test.go`

**Interfaces:**
- Produces:
  - `func resolveACPCwd(ctx context.Context, ws workspace.Service, cfg Config) (string, error)` — 原 `(*bridge).resolveCwd` 的函数体；`resolveCwd` 改为调用它。
  - `func buildACPCmd(ctx, processCtx context.Context, sb capsandbox.Service, cwd string, argv []string, env map[string]string) (*exec.Cmd, error)` — `sb.WrapArgv(ctx, cwd, argv)` → `exec.CommandContext(processCtx, ...)`，设置 `Dir=cwd`、`configureCmdProcessGroup`、`Env=commandEnv(env)`；wrap 失败返回 `fmt.Errorf("acp sandbox wrap: %w", err)`。不设置 Stdin/Stdout/Stderr。

- [ ] **Step 1: Write the failing test** `TestBuildACPCmdWrapsArgvAndEnv`：用 `agenttest.RecordingSandbox{WrappedArgv: []string{"/wrapped", "x"}}`，调用 `buildACPCmd(ctx, ctx, rec, dir, []string{"/bin/a", "-f"}, map[string]string{"CODEX_HOME": "/h"})`，断言：`cmd.Path` 或 `cmd.Args[0] == "/wrapped"`、`cmd.Dir == dir`、`cmd.Env` 含 `"CODEX_HOME=/h"`、rec 记录到的原始 argv 为 `["/bin/a","-f"]`。
- [ ] **Step 2: Run to verify it fails**
  Run: `go test ./plugins/agent/acpremote -run TestBuildACPCmdWrapsArgvAndEnv`
  Expected: FAIL（`undefined: buildACPCmd`）
- [ ] **Step 3: 实现两个函数，`connectSubprocess` 与 `resolveCwd` 改用它们**（行为不变，`cmd.Stderr = os.Stderr` 留在 `connectSubprocess`）。
- [ ] **Step 4: Run the package tests**
  Run: `go test ./plugins/agent/acpremote`
  Expected: PASS（含既有 `TestConnectSubprocessSandboxWrapArgv`）
- [ ] **Step 5: Commit** `refactor(acp-remote): share subprocess command construction`

---

### Task 2: 后台登录进程管理器

**Files:**
- Create: `plugins/agent/acpremote/login.go`
- Test: `plugins/agent/acpremote/login_test.go`

**Interfaces:**
- Consumes: `terminateProcessGroup(cmd *exec.Cmd)`（`proc_unix.go` / `proc_other.go`）。
- Produces:
  - `type loginManager struct`，`func newLoginManager() *loginManager`（字段 `timeout`、`promptWait` 默认取全局常量，测试可直接改写）。
  - `func (m *loginManager) Start(ctx context.Context, key string, cmd *exec.Cmd) (string, error)` — 终止同 key 旧进程；`cmd` 的 Stdout/Stderr 合并写入限长尾部缓冲（去 ANSI：`\x1b\[[0-9;?]*[ -/]*[@-~]`）；保留 `cmd.StdinPipe()` 供二期使用；启动后等待：缓冲中出现 `https?://\S+`、`promptWait` 到期、进程退出、`ctx` 取消、管理器关闭，任一发生即返回当前输出。进程在 `timeout` 后被 `terminateProcessGroup`。
  - `func (m *loginManager) Status(key string) (string, bool)` — 无记录返回 `"", false`；否则返回 `运行中` 或 `已退出（退出码 N）` 加输出最后 20 行。
  - `func (m *loginManager) Close()` — 终止全部进程，唤醒所有等待中的 `Start`；之后 `Start` 返回错误。
  - 常量 `loginTimeout`、`loginPromptWait`、`loginOutputCap` 按 Global Constraints。

测试用 `t.TempDir()` 下的 `/bin/sh` 脚本作为登录命令，`exec.Command("/bin/sh", script)` 构造 cmd。

- [ ] **Step 1: Write the failing tests**
  - `TestLoginStartReturnsOnURL`：脚本 `echo 'Open https://auth.openai.com/codex/device'; echo 'code ABCD-EFGHI'; sleep 30`；`promptWait=5s`；断言返回在 2s 内、含 `https://auth.openai.com/codex/device`；`Status` 含 `运行中`。
  - `TestLoginStartURLSplitAcrossWrites`：脚本 `printf 'https://auth.op'; sleep 0.2; printf 'enai.com/x\n'; sleep 30`；断言返回含 `https://auth.openai.com/x`。
  - `TestLoginStartReturnsAfterPromptWait`：脚本 `echo waiting; sleep 30`；`promptWait=200ms`；断言返回含 `waiting`，耗时 < 2s。
  - `TestLoginStartProcessExits`：脚本 `echo bad; exit 3`；断言返回含 `bad`；随后 `Status` 含 `退出码 3`。
  - `TestLoginStartStripsANSI`：脚本输出 `\033[94mhttps://auth.openai.com/y\033[0m`；断言返回含 `https://auth.openai.com/y` 且不含 `\x1b`。
  - `TestLoginRestartKillsPrevious`：同 key 连续两次 `Start`；断言第一次的进程已退出（`cmd.ProcessState != nil` 或 Wait 返回）。
  - `TestLoginKeysIsolated`：key `a`、`b` 各 `Start`；断言二者 `Status` 都为 `运行中`。
  - `TestLoginOutputCapped`：脚本输出 200 KiB 后 `sleep 30`；断言内部缓冲长度 ≤ `loginOutputCap`、返回文本 ≤ `loginOutputCap`。
  - `TestLoginTimeoutKills`：`timeout=300ms`、脚本 `sleep 30`；断言 1s 内 `Status` 为已退出。
  - `TestLoginCloseUnblocksStart`：`promptWait=10s`、脚本 `sleep 30`；goroutine 中 `Start`，100ms 后 `Close()`；断言 `Start` 在 1s 内返回且进程已退出；之后再次 `Start` 返回错误。
  - `TestLoginStatusUnknownKey`：断言 `Status("none")` 返回 `false`。
- [ ] **Step 2: Run to verify they fail**
  Run: `go test ./plugins/agent/acpremote -run 'TestLogin'`
  Expected: FAIL（`undefined: newLoginManager`）
- [ ] **Step 3: 实现 `login.go`**：每个 key 一个状态（cmd、尾部缓冲、退出码、`done` 通道、URL 通知通道）；读输出的 goroutine 写缓冲后检查 URL；`cmd.Wait` 的 goroutine 记录退出码并关闭 `done`；超时用 `time.AfterFunc` 调 `terminateProcessGroup`。
- [ ] **Step 4: Run tests with race detector**
  Run: `go test -race ./plugins/agent/acpremote -run 'TestLogin'`
  Expected: PASS
- [ ] **Step 5: Commit** `feat(acp-remote): add background login process manager`

---

### Task 3: 登录命令、配置字段与认证提示

**Files:**
- Modify: `plugins/agent/acpremote/acpremote.go`（`Config` 加 `LoginCommand`；`Runtime` 加 `logins *loginManager`，在 `New` 中 `newLoginManager()`；`ShutdownHooks` 中调用 `a.logins.Close()`）
- Modify: `plugins/agent/acpremote/commands.go:17`（`Commands()`）
- Modify: `plugins/agent/acpremote/login.go`（加命令类型）
- Modify: `plugins/agent/acpremote/auth_guidance.go:46-73`（`authHintForError`）
- Test: `plugins/agent/acpremote/login_test.go`、`plugins/agent/acpremote/auth_guidance_test.go`

**Interfaces:**
- Consumes: Task 1 `resolveACPCwd`、`buildACPCmd`；Task 2 `loginManager.Start/Status/Close`。
- Produces:
  - `type loginCommand struct{ runtime *Runtime }`，实现 `agentkit.Command` 与 `agentkit.CommandLogSanitizer`。
  - `Name()` 按 Global Constraints；`Description()`：`"remote login for this ACP agent's CLI: /<name> starts or restarts, /<name> status shows progress"`。
  - `SanitizeArgsForLog(args)`：`args` 去空白后为 `""` 或 `"status"` 原样返回，否则返回 `"[redacted]"`。
  - `CommandExec(ctx, args)`：
    - key = `a.workspace.Resolve(ctx, ".")` 的结果；cwd = `resolveACPCwd(ctx, a.workspace, a.cfg)`。
    - `""`：`buildACPCmd(ctx, a.processCtx, a.sandbox, cwd, a.cfg.LoginCommand, a.cfg.Env)` → `a.logins.Start(ctx, key, cmd)`；返回输出 + 换行 + `完成授权后直接继续对话；可用 /<name> status 查看进度。`。启动失败（`*exec.Error` 或 `Start` 返回的启动错误）返回 `fmt.Errorf("登录命令 %v 无法启动：%w；请安装对应 CLI 或调整 loginCommand", a.cfg.LoginCommand, err)`。
    - `"status"`：有记录返回 `Status` 文本；无记录返回 `没有进行中的登录，执行 /<name> 开始。`。
    - 其他：返回用法错误，内容为上面两种用法。
  - `authHintForError`：`len(a.cfg.LoginCommand) > 0` 时在 hint 末尾追加 `"\n可执行 /" + 登录命令名 + " 远程登录。"`（自定义 `AuthHint` 时同样追加）。

- [ ] **Step 1: Write the failing tests**
  - `TestCommandsIncludeLoginWhenConfigured`：`Config{ID: "Codex", LoginCommand: []string{"/bin/true"}}` 的 `Commands()` 含名为 `acp-codex-login` 的命令；`LoginCommand` 为空时只有 `acp-codex`。
  - `TestLoginCommandUsesSandboxAndEnv`：`rtworkspace.Static(root)`、`RecordingSandbox{WrappedArgv: []string{"/bin/sh", script}}`（脚本 `echo https://auth.openai.com/z; echo "$CODEX_HOME"; sleep 30`）、`Env{"CODEX_HOME": "/h"}`；`CommandExec(ctx, "")` 返回含 `https://auth.openai.com/z`；rec 记录的原始 argv 等于 `LoginCommand`；之后 `CommandExec(ctx, "status")` 含 `运行中`；测试结束调用 `ShutdownHooks`。
  - `TestLoginCommandStatusWithoutLogin`：返回含 `没有进行中的登录`。
  - `TestLoginCommandMissingCLI`：`LoginCommand: []string{"/nonexistent/codex"}`，沙箱为 `capsandbox.Disabled()`；错误含 `loginCommand`。
  - `TestLoginCommandUnknownArgs`：`CommandExec(ctx, "foo")` 返回错误且含 `status`。
  - `TestLoginCommandSanitizer`：`""`→`""`、`"status"`→`"status"`、`"abc-123"`→`"[redacted]"`。
  - `TestAuthHintMentionsLoginCommand`（`auth_guidance_test.go`）：带 `LoginCommand` 时 `authHintForError(acp.NewAuthRequired(nil))` 含 `/acp-codex-login`；不带时不含 `-login`。
- [ ] **Step 2: Run to verify they fail**
  Run: `go test ./plugins/agent/acpremote -run 'TestCommandsIncludeLogin|TestLoginCommand|TestAuthHintMentionsLogin'`
  Expected: FAIL（`unknown field LoginCommand`）
- [ ] **Step 3: 实现上述改动。**
- [ ] **Step 4: 确认 slash 分发不写 Session**：阅读 `runtime/command/registry.go` 的 `Dispatch` 及其调用方（`grep -rn "Commands.Dispatch\|\.Dispatch(ctx" --include=*.go .`），确认命令输出不经过 SessionStore/模型上下文；若某条入口会写入 Session，停下并报告，不自行改动。
- [ ] **Step 5: Run package tests with race**
  Run: `go test -race ./plugins/agent/acpremote`
  Expected: PASS
- [ ] **Step 6: Commit** `feat(acp-remote): add /acp-<id>-login remote login command`

---

### Task 4: preset、配置目录与文档

**Files:**
- Modify: `config.base.yaml:185`（`adminOnly` 注释示例加 `acp-codex-login`）
- Modify: `config.base.yaml:308-322`（codex 实例：注释、`authHint`、新增 `loginCommand`）
- Modify: `docs/plugin-catalog.zh.md:305-320`（Codex 授权说明与示例）
- Regenerate: `docs/config-catalog.zh.md` 及 config catalog JSON、`config/testdata/presets/*.resolved.yaml`

**Interfaces:**
- Consumes: Task 3 的 `loginCommand` JSON 字段。

- [ ] **Step 1: 改 `config.base.yaml` codex 实例**
  - `loginCommand: [npx, -y, "@openai/codex", login, --device-auth]`（codex-acp 自带 codex，宿主未必单独安装 `codex`；用 npx 与 adapter 的启动方式一致）。
  - `authHint`：`"Codex ACP 认证失败。可执行 /acp-codex-login 远程登录，或配置 CODEX_API_KEY / OPENAI_API_KEY。"`
  - 上方注释中的 `/sh codex login` 改为 `/acp-codex-login`。
  - `adminOnly` 示例改为 `[shell, sh, cron, env, mcp, openapi, send, acp-codex-login]`。
- [ ] **Step 2: 改 `docs/plugin-catalog.zh.md` Codex 段**：示例 YAML 同步 Step 1；说明登录态位置（默认 `$HOME/.codex`；沙箱下 `$HOME` 为租户根，`homeRef: host` 则全局一份；可在 `env` 配 `CODEX_HOME`，目录需预先存在）、多租户必须启用沙箱、未配管理员时执行者会改变全体账号。
- [ ] **Step 3: 重新生成配置目录**
  Run: `go run ./scripts/gen-config-catalog`
  Expected: `docs/config-catalog.zh.md` 只新增 `loginCommand` 一行（及 JSON 对应项）。
- [ ] **Step 4: 刷新 preset golden**
  Run: `cd config && OPENAI_API_KEY=test-key LANGFUSE_PUBLIC_KEY=pk-test LANGFUSE_SECRET_KEY=sk-test go run regen_presets_golden.go`
  Expected: `git diff config/testdata` 只出现 codex 实例的 `loginCommand` 与 `authHint` 变化。
- [ ] **Step 5: 全量验证**
  Run: `scripts/test.sh unit && scripts/test.sh integration`
  Expected: 全部 PASS
- [ ] **Step 6: Commit** `feat(presets): enable codex remote login command`

---

### Task 5: 实测与连接代际（按结果决定）

**Files:**
- Modify（仅当 Step 2 判定需要）: `plugins/agent/acpremote/acpremote.go`、`bridge.go`、`bridge_conn.go:211`、`login.go`
- Modify: `docs/superpowers/specs/2026-12-10-acp-cli-login-design.md` §8（记录实测结果）

**Interfaces:**
- Consumes: Task 2 `loginManager`、Task 3 命令。
- Produces（仅当需要）: `loginManager` 增加 `onSuccess func()`，进程以 0 退出时调用；`Runtime.authGen atomic.Uint64`；`subprocess.authGen uint64` 在连接时记录；`connectSubprocess` 复用条件追加 `st.proc.authGen == <当前值>`。

- [ ] **Step 1: 真实环境手工验证**（本机 codex-cli 0.175.0，不启用沙箱）
  - 启动带 codex 实例的 agentkit（`releaseSubprocessAfterTurn: false`，使用连接池），临时把 `~/.codex/auth.json` 移走，确认对话报认证失败且提示含 `/acp-codex-login`。
  - 执行 `/acp-codex-login`，确认返回含 `https://auth.openai.com/...` 与一次性码；在浏览器完成授权；`status` 显示 `已退出（退出码 0）`。
  - **不重启服务**，在同一会话继续对话，记录是否成功。
  - 另测：`env.CODEX_HOME` 指向不存在的目录时 `codex login --device-auth` 的表现。
  - 测完恢复 `~/.codex/auth.json`。
- [ ] **Step 2: 判定**：同一会话登录后对话成功 → 不做代际，跳到 Step 5；失败 → 继续 Step 3。
- [ ] **Step 3: Write the failing test** `TestLoginSuccessForcesReconnect`：`loginManager.onSuccess` 被调用后，`bridge` 下一次 `ensureConn` 启动新进程（参照 `bridge_test.go` 中计数子进程启动次数的写法），断言启动次数从 1 变为 2；进程以非 0 退出时次数不变。
- [ ] **Step 4: 实现代际并通过测试**
  Run: `go test -race ./plugins/agent/acpremote`
  Expected: PASS
- [ ] **Step 5: 把实测结果写进设计文档 §8**（是否重读 `auth.json`、设备码实际输出、`CODEX_HOME` 不存在时的表现），并跑 `scripts/test.sh unit`。
- [ ] **Step 6: Commit** `docs(acp-remote): record codex login verification`（若实现了代际则为 `feat(acp-remote): reconnect after successful login`）

---

## 未覆盖项

- Linux `sysint`（bwrap 下登录凭据对 ACP 子进程可见）：本机为 macOS，无法验证，交付时明确报告未验证；若有 Linux 环境，执行 `scripts/test.sh sysint`。
