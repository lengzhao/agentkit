package acpremote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/runtime/command"
)

const (
	// loginTimeout bounds how long a CLI login may wait for the user.
	loginTimeout = 15 * time.Minute
	// loginPromptWait bounds how long the starting command waits for output.
	loginPromptWait = 30 * time.Second
	// loginSettle is how long output keeps being collected after the URL:
	// CLIs print the one-time code on the lines after the link.
	loginSettle = time.Second
	// loginSubmitWait bounds how long a pasted code waits for the CLI to finish.
	loginSubmitWait = 60 * time.Second
	// loginCodeMax bounds a pasted authorization code.
	loginCodeMax = 4096
	// loginCodePieceMin is the shortest code piece redacted from output.
	loginCodePieceMin = 8
	// loginStatusWait bounds the login status command.
	loginStatusWait = 30 * time.Second
	// loginOutputCap bounds the retained login output.
	loginOutputCap   = 64 << 10
	loginStatusLines = 20
)

var (
	loginANSI = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	// A URL counts once whitespace ends it, so a URL split across writes is whole.
	loginURL = regexp.MustCompile(`https?://\S+\s`)
	// loginCode is a pasted authorization code as CLIs read it: one line of
	// printable non-space characters.
	loginCode = regexp.MustCompile(`^[\x21-\x7e]+$`)
	// loginCodeSep splits a pasted code into pieces that output may echo.
	loginCodeSep = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

	errLoginClosed      = errors.New("acp-remote: login manager closed")
	errInvalidLoginCode = errors.New("acp-remote: invalid authorization code")
	errLoginSubmitted   = errors.New("acp-remote: authorization code already submitted")
	errNoLogin          = errors.New("acp-remote: no running login")
)

// loginManager runs CLI login commands in the background, at most one per key
// (the tenant), so a user can finish the browser step on their own device.
// Nothing is persisted: a restart forgets pending logins.
type loginManager struct {
	timeout    time.Duration
	promptWait time.Duration
	settle     time.Duration
	submitWait time.Duration

	mu        sync.Mutex
	logins    map[string]*loginProcess
	closed    bool
	closing   chan struct{}
	closeOnce sync.Once
}

func newLoginManager() *loginManager { return newLoginManagerWithTimeout(loginTimeout) }

func newLoginManagerWithTimeout(timeout time.Duration) *loginManager {
	return &loginManager{
		timeout:    timeout,
		promptWait: loginPromptWait,
		settle:     loginSettle,
		submitWait: loginSubmitWait,
		logins:     map[string]*loginProcess{},
		closing:    make(chan struct{}),
	}
}

type loginProcess struct {
	cmd *exec.Cmd
	// stdin stays open for logins that read a pasted authorization code.
	stdin io.WriteCloser
	out   loginOutput

	urlSeen  chan struct{}
	urlOnce  sync.Once
	started  chan struct{} // closed once cmd.Start succeeded
	done     chan struct{}
	exitCode int // written before done is closed
	timer    *time.Timer

	// A nonempty submitted code reserves the single write and stays available for redaction.
	submitMu  sync.Mutex
	submitted string
}

// output returns the login output with any pasted code redacted.
func (p *loginProcess) output() string {
	p.submitMu.Lock()
	text := p.out.String()
	code := p.submitted
	p.submitMu.Unlock()
	return redactLoginCode(text, code)
}

// redactLoginCode removes a pasted code from CLI output that may echo it,
// whole or in the pieces between separators (code#state, code.part).
func redactLoginCode(out, code string) string {
	if code == "" {
		return out
	}
	out = strings.ReplaceAll(out, code, "[code]")
	for _, part := range loginCodeSep.Split(code, -1) {
		if len(part) >= loginCodePieceMin {
			out = strings.ReplaceAll(out, part, "[code]")
		}
	}
	return out
}

// Write receives both stdout and stderr of the login command.
func (p *loginProcess) Write(b []byte) (int, error) {
	p.out.append(b)
	if hasLoginURL(p.out.String()) {
		p.urlOnce.Do(func() { close(p.urlSeen) })
	}
	return len(b), nil
}

// hasLoginURL reports whether out holds a complete URL outside npm's own
// messages: npx prints "npm warn ... https://..." lines before the CLI runs.
func hasLoginURL(out string) bool {
	for _, line := range strings.SplitAfter(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "npm ") {
			continue
		}
		if loginURL.MatchString(line) {
			return true
		}
	}
	return false
}

func (p *loginProcess) stop() {
	select {
	case <-p.started:
	case <-p.done:
		return
	}
	select {
	case <-p.done:
		return
	default:
	}
	terminateProcessGroup(p.cmd)
}

// Start replaces any login running under key with cmd and returns its output
// shortly (settle) after a URL appears, or when promptWait elapses, the process exits, ctx ends or the
// manager closes. The process keeps running until it exits or times out.
func (m *loginManager) Start(ctx context.Context, key string, cmd *exec.Cmd) (string, error) {
	p := &loginProcess{cmd: cmd, urlSeen: make(chan struct{}), started: make(chan struct{}), done: make(chan struct{})}
	cmd.Stdout = p
	cmd.Stderr = p
	cmd.WaitDelay = time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	p.stdin = stdin

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return "", errLoginClosed
	}
	old := m.logins[key]
	m.logins[key] = p
	m.mu.Unlock()
	if old != nil {
		old.stop()
		<-old.done
	}

	if err := cmd.Start(); err != nil {
		m.mu.Lock()
		if m.logins[key] == p {
			delete(m.logins, key)
		}
		m.mu.Unlock()
		p.exitCode = -1
		close(p.done)
		return "", err
	}
	p.timer = time.AfterFunc(m.timeout, p.stop)
	close(p.started)
	go func() {
		_ = cmd.Wait()
		p.exitCode = -1
		if cmd.ProcessState != nil {
			p.exitCode = cmd.ProcessState.ExitCode()
		}
		p.timer.Stop()
		close(p.done)
	}()

	wait := time.NewTimer(m.promptWait)
	defer wait.Stop()
	select {
	case <-p.urlSeen:
		settle := time.NewTimer(m.settle)
		defer settle.Stop()
		select {
		case <-settle.C:
		case <-p.done:
		case <-ctx.Done():
		case <-m.closing:
		}
	case <-p.done:
	case <-wait.C:
	case <-ctx.Done():
	case <-m.closing:
	}
	return p.output(), nil
}

// Status reports whether the login under key is running and its recent output.
func (m *loginManager) Status(key string) (string, bool) {
	m.mu.Lock()
	p := m.logins[key]
	m.mu.Unlock()
	if p == nil {
		return "", false
	}
	state := "运行中"
	select {
	case <-p.done:
		state = fmt.Sprintf("已退出（退出码 %d）", p.exitCode)
	default:
	}
	lines := strings.Split(strings.TrimRight(p.output(), "\n"), "\n")
	if len(lines) > loginStatusLines {
		lines = lines[len(lines)-loginStatusLines:]
	}
	return state + "\n" + strings.Join(lines, "\n"), true
}

// Submit writes a pasted authorization code to the running login under key
// and waits up to submitWait for it to finish. It returns the output written
// after the code (code redacted) and, once finished, the exit code.
func (m *loginManager) Submit(ctx context.Context, key, code string) (out string, exitCode int, exited bool, err error) {
	if len(code) > loginCodeMax || !loginCode.MatchString(code) {
		return "", 0, false, errInvalidLoginCode
	}
	m.mu.Lock()
	p := m.logins[key]
	m.mu.Unlock()
	if p == nil {
		return "", 0, false, errNoLogin
	}
	select {
	case <-p.done:
		return "", 0, false, errNoLogin
	default:
	}
	// Reserve before writing. A failed write can still have sent part of the code.
	p.submitMu.Lock()
	if p.submitted != "" {
		p.submitMu.Unlock()
		return "", 0, false, errLoginSubmitted
	}
	p.submitted = code
	p.submitMu.Unlock()
	before := len(p.output())
	if _, err := io.WriteString(p.stdin, code+"\n"); err != nil {
		return "", 0, false, errNoLogin
	}
	wait := time.NewTimer(m.submitWait)
	defer wait.Stop()
	select {
	case <-p.done:
		exited = true
		exitCode = p.exitCode
	case <-wait.C:
	case <-ctx.Done():
	case <-m.closing:
	}
	all := p.output()
	if before <= len(all) {
		out = all[before:]
	} else {
		out = all
	}
	return out, exitCode, exited, nil
}

// Exited reports the exit code once the login under key has finished.
func (m *loginManager) Exited(key string) (int, bool) {
	m.mu.Lock()
	p := m.logins[key]
	m.mu.Unlock()
	if p == nil {
		return 0, false
	}
	select {
	case <-p.done:
		return p.exitCode, true
	default:
		return 0, false
	}
}

// Close terminates every login and wakes waiting Start calls; later Starts fail.
func (m *loginManager) Close() {
	m.closeOnce.Do(func() {
		m.mu.Lock()
		m.closed = true
		close(m.closing)
		running := make([]*loginProcess, 0, len(m.logins))
		for _, p := range m.logins {
			running = append(running, p)
		}
		m.mu.Unlock()
		// Shutdown hooks must not block; stop waits for the process group.
		for _, p := range running {
			go p.stop()
		}
	})
}

// loginOutput keeps the last loginOutputCap bytes of output.
type loginOutput struct {
	mu  sync.Mutex
	buf []byte
}

func (o *loginOutput) append(b []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.buf = append(o.buf, b...)
	if over := len(o.buf) - loginOutputCap; over > 0 {
		o.buf = append(o.buf[:0], o.buf[over:]...)
	}
}

func (o *loginOutput) Len() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.buf)
}

// String returns the output without ANSI escape sequences.
func (o *loginOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return loginANSI.ReplaceAllString(string(o.buf), "")
}

func loginCommandName(id agentkit.AgentID) string {
	return "acp-" + strings.ToLower(string(id)) + "-login"
}

// loginCommand is /acp-<id>-login: start (or restart) the configured CLI
// login, or show its progress. It never touches the session.
type loginCommand struct{ runtime *Runtime }

func (c loginCommand) Name() string { return loginCommandName(c.runtime.id) }
func (loginCommand) Alias() string  { return "" }
func (c loginCommand) Description() string {
	return fmt.Sprintf("remote login for this ACP agent's CLI: /%[1]s starts or restarts, /%[1]s <code> submits the code the sign-in page shows, /%[1]s status shows progress", c.Name())
}

// SanitizeArgsForLog redacts anything but the known subcommand: other args
// are a pasted authorization code.
func (loginCommand) SanitizeArgsForLog(args string) string {
	switch args = strings.TrimSpace(args); args {
	case "", "status":
		return args
	default:
		return "[redacted]"
	}
}

func (c loginCommand) usage() string {
	if c.runtime.cfg.Login.Input == LoginInputStdin {
		return fmt.Sprintf("用法：/%[1]s 开始或重新开始登录；/%[1]s <授权码> 提交授权页面显示的授权码；/%[1]s status 查看登录进度。", c.Name())
	}
	return fmt.Sprintf("用法：/%[1]s 开始或重新开始登录；/%[1]s status 查看登录进度。", c.Name())
}

// loginEnv is the ACP env plus login-only variables.
func (a *Runtime) loginEnv() map[string]string {
	if len(a.cfg.Login.Env) == 0 {
		return a.cfg.Env
	}
	env := make(map[string]string, len(a.cfg.Env)+len(a.cfg.Login.Env))
	for k, v := range a.cfg.Env {
		env[k] = v
	}
	for k, v := range a.cfg.Login.Env {
		env[k] = v
	}
	return env
}

// loginVerified runs the configured status command; ok without one.
func (a *Runtime) loginVerified(ctx context.Context) (configured, ok bool, err error) {
	if len(a.cfg.Login.StatusCommand) == 0 {
		return false, true, nil
	}
	cwd, err := resolveACPCwd(ctx, a.workspace, a.cfg)
	if err != nil {
		return true, false, err
	}
	account, err := a.cfg.Account.accountFor(ctx)
	if err != nil {
		return true, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, loginStatusWait)
	defer cancel()
	cmdCtx, env := account.apply(ctx, a.loginEnv())
	cmd, err := buildACPCmd(cmdCtx, cmdCtx, a.sandbox, cwd, a.cfg.Login.StatusCommand, env)
	if err != nil {
		return true, false, err
	}
	// The output may name the account; only the exit status is reported.
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return true, false, nil
		}
		return true, false, err
	}
	return true, true, nil
}

// statusSuffix reports the verified sign-in state when a status command is set.
func (c loginCommand) statusSuffix(ctx context.Context) string {
	configured, ok, err := c.runtime.loginVerified(ctx)
	switch {
	case !configured:
		return ""
	case err != nil:
		return "\n登录状态检查失败：" + err.Error()
	case ok:
		return "\n登录状态：已登录。"
	default:
		return "\n登录状态：未登录。"
	}
}

func (c loginCommand) CommandExec(ctx context.Context, args string) (string, error) {
	a := c.runtime
	key, err := a.workspace.Resolve(ctx, ".")
	if err != nil {
		return "", err
	}
	account, err := a.cfg.Account.accountFor(ctx)
	if err != nil {
		return "", err
	}
	if account.ref != "" {
		// One pending login per account (any tenant may sign it in).
		key = "account:" + account.ref
	}
	// Without a sandbox every user shares the service account's credentials,
	// so only an admin may replace them or see the pending one-time code
	// (status); a sandbox gives each tenant its own, and a hosted account
	// directory belongs to that account only.
	if account.ref == "" && !a.sandbox.Enabled() && !command.IsAdmin(ctx) {
		return "", fmt.Errorf("未启用沙箱时登录会替换所有用户共用的凭据，仅管理员可执行 /%s；请在 commands 配置 admins", c.Name())
	}
	switch strings.TrimSpace(args) {
	case "":
	case "status":
		if status, ok := a.logins.Status(key); ok {
			if _, exited := a.logins.Exited(key); !exited {
				return status, nil
			}
			return status + c.statusSuffix(ctx), nil
		}
		return fmt.Sprintf("没有进行中的登录，执行 /%s 开始。", c.Name()) + c.statusSuffix(ctx), nil
	default:
		if a.cfg.Login.Input != LoginInputStdin {
			return "", fmt.Errorf("该登录不需要提交授权码，在授权页面完成即可。\n%s", c.usage())
		}
		return c.submit(ctx, key, strings.TrimSpace(args))
	}
	cwd, err := resolveACPCwd(ctx, a.workspace, a.cfg)
	if err != nil {
		return "", err
	}
	cmdCtx, env := account.apply(ctx, a.loginEnv())
	cmd, err := buildACPCmd(cmdCtx, a.processCtx, a.sandbox, cwd, a.cfg.Login.Command, env)
	if err != nil {
		return "", err
	}
	out, err := a.logins.Start(ctx, key, cmd)
	if errors.Is(err, errLoginClosed) {
		return "", err
	}
	if err != nil {
		return "", fmt.Errorf("登录命令 %v 无法启动：%w；请安装对应 CLI 或调整 loginCommand", a.cfg.Login.Command, err)
	}
	out = strings.TrimRight(out, "\n")
	// A sandbox wrapper starts even when the CLI is missing inside it, so an
	// early non-zero exit is the only sign of a broken login command.
	if code, exited := a.logins.Exited(key); exited {
		if code != 0 {
			return "", fmt.Errorf("登录命令 %v 退出（退出码 %d）：\n%s\n请确认对应 CLI 可用或调整 loginCommand", a.cfg.Login.Command, code, out)
		}
		return out + "\n\n登录命令已完成，可直接继续对话。", nil
	}
	if a.cfg.Login.Input == LoginInputStdin {
		return out + fmt.Sprintf("\n\n在自己的设备上打开链接完成授权，再发送 /%[1]s <授权页面显示的授权码> 提交。可用 /%[1]s status 查看进度。", c.Name()), nil
	}
	return out + fmt.Sprintf("\n\n在自己的设备上完成授权后直接继续对话；可用 /%s status 查看进度。", c.Name()), nil
}

// submit passes a pasted authorization code to the running login.
func (c loginCommand) submit(ctx context.Context, key, code string) (string, error) {
	out, exitCode, exited, err := c.runtime.logins.Submit(ctx, key, code)
	if errors.Is(err, errInvalidLoginCode) {
		return "", errors.New(c.usage())
	}
	if errors.Is(err, errLoginSubmitted) {
		return "", fmt.Errorf("本次登录已提交授权码，请用 /%s status 查看进度。", c.Name())
	}
	if errors.Is(err, errNoLogin) {
		return "", fmt.Errorf("没有等待授权码的登录，先执行 /%s 获取授权链接。\n%s", c.Name(), c.usage())
	}
	if err != nil {
		return "", err
	}
	out = strings.TrimSpace(out)
	if !exited {
		return fmt.Sprintf("已提交授权码，登录仍在进行；可用 /%s status 查看进度。", c.Name()), nil
	}
	if exitCode != 0 {
		return "", fmt.Errorf("登录失败（退出码 %d）：\n%s\n请重新执行 /%s 获取新的授权链接。", exitCode, out, c.Name())
	}
	if configured, ok, err := c.runtime.loginVerified(ctx); configured && (err != nil || !ok) {
		if err == nil {
			err = errors.New("状态命令报告未登录")
		}
		return "", fmt.Errorf("登录命令已结束，但登录状态检查未通过：%v\n请重新执行 /%s。", err, c.Name())
	}
	return "登录成功，可直接继续对话。", nil
}

var (
	_ agentkit.Command             = loginCommand{}
	_ agentkit.CommandLogSanitizer = loginCommand{}
)
