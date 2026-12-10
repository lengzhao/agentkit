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
	// loginOutputCap bounds the retained login output.
	loginOutputCap   = 64 << 10
	loginStatusLines = 20
)

var (
	loginANSI = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	// A URL counts once whitespace ends it, so a URL split across writes is whole.
	loginURL = regexp.MustCompile(`https?://\S+\s`)

	errLoginClosed = errors.New("acp-remote: login manager closed")
)

// loginManager runs CLI login commands in the background, at most one per key
// (the tenant), so a user can finish the browser step on their own device.
// Nothing is persisted: a restart forgets pending logins.
type loginManager struct {
	timeout    time.Duration
	promptWait time.Duration
	settle     time.Duration

	mu        sync.Mutex
	logins    map[string]*loginProcess
	closed    bool
	closing   chan struct{}
	closeOnce sync.Once
}

func newLoginManager() *loginManager {
	return &loginManager{
		timeout:    loginTimeout,
		promptWait: loginPromptWait,
		settle:     loginSettle,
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
	return p.out.String(), nil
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
	lines := strings.Split(strings.TrimRight(p.out.String(), "\n"), "\n")
	if len(lines) > loginStatusLines {
		lines = lines[len(lines)-loginStatusLines:]
	}
	return state + "\n" + strings.Join(lines, "\n"), true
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
	return fmt.Sprintf("remote login for this ACP agent's CLI: /%[1]s starts or restarts, /%[1]s status shows progress", c.Name())
}

// SanitizeArgsForLog redacts anything but the known subcommand; a later
// login flow may pass a pasted authorization code here.
func (loginCommand) SanitizeArgsForLog(args string) string {
	switch args = strings.TrimSpace(args); args {
	case "", "status":
		return args
	default:
		return "[redacted]"
	}
}

func (c loginCommand) usage() string {
	return fmt.Sprintf("用法：/%[1]s 开始或重新开始登录；/%[1]s status 查看登录进度。", c.Name())
}

func (c loginCommand) CommandExec(ctx context.Context, args string) (string, error) {
	a := c.runtime
	key, err := a.workspace.Resolve(ctx, ".")
	if err != nil {
		return "", err
	}
	// Without a sandbox every user shares the service account's credentials,
	// so only an admin may replace them or see the pending one-time code
	// (status); a sandbox gives each tenant its own.
	if !a.sandbox.Enabled() && !command.IsAdmin(ctx) {
		return "", fmt.Errorf("未启用沙箱时登录会替换所有用户共用的凭据，仅管理员可执行 /%s；请在 commands 配置 admins", c.Name())
	}
	switch strings.TrimSpace(args) {
	case "":
	case "status":
		if status, ok := a.logins.Status(key); ok {
			return status, nil
		}
		return fmt.Sprintf("没有进行中的登录，执行 /%s 开始。", c.Name()), nil
	default:
		return "", errors.New(c.usage())
	}
	cwd, err := resolveACPCwd(ctx, a.workspace, a.cfg)
	if err != nil {
		return "", err
	}
	cmd, err := buildACPCmd(ctx, a.processCtx, a.sandbox, cwd, a.cfg.LoginCommand, a.cfg.Env)
	if err != nil {
		return "", err
	}
	out, err := a.logins.Start(ctx, key, cmd)
	if errors.Is(err, errLoginClosed) {
		return "", err
	}
	if err != nil {
		return "", fmt.Errorf("登录命令 %v 无法启动：%w；请安装对应 CLI 或调整 loginCommand", a.cfg.LoginCommand, err)
	}
	out = strings.TrimRight(out, "\n")
	// A sandbox wrapper starts even when the CLI is missing inside it, so an
	// early non-zero exit is the only sign of a broken login command.
	if code, exited := a.logins.Exited(key); exited {
		if code != 0 {
			return "", fmt.Errorf("登录命令 %v 退出（退出码 %d）：\n%s\n请确认对应 CLI 可用或调整 loginCommand", a.cfg.LoginCommand, code, out)
		}
		return out + "\n\n登录命令已完成，可直接继续对话。", nil
	}
	return out + fmt.Sprintf("\n\n完成授权后直接继续对话；可用 /%s status 查看进度。", c.Name()), nil
}

var (
	_ agentkit.Command             = loginCommand{}
	_ agentkit.CommandLogSanitizer = loginCommand{}
)
