package acpremote

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lengzhao/agentkit"
	capsandbox "github.com/lengzhao/agentkit/cap/sandbox"
	rtworkspace "github.com/lengzhao/agentkit/runtime/workspace"
	"github.com/lengzhao/agentkit/testing/agenttest"
)

// loginScript writes a /bin/sh script standing in for a CLI login command.
func loginScript(t *testing.T, body string) *exec.Cmd {
	t.Helper()
	path := filepath.Join(t.TempDir(), "login.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", path)
	configureCmdProcessGroup(cmd)
	return cmd
}

func testLoginManager(t *testing.T) *loginManager {
	t.Helper()
	m := newLoginManager()
	m.promptWait = 5 * time.Second
	t.Cleanup(m.Close)
	return m
}

func waitLoginStatus(t *testing.T, m *loginManager, key, want string) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		status, _ := m.Status(key)
		if strings.Contains(status, want) {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("status %q does not contain %q", status, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestLoginStartReturnsOnURL(t *testing.T) {
	t.Parallel()
	m := testLoginManager(t)
	start := time.Now()
	out, err := m.Start(context.Background(), "k", loginScript(t, "echo 'Open https://auth.openai.com/codex/device'; echo 'code ABCD-EFGHI'; sleep 30"))
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("Start took %v", time.Since(start))
	}
	if !strings.Contains(out, "https://auth.openai.com/codex/device") {
		t.Fatalf("output = %q", out)
	}
	if status, ok := m.Status("k"); !ok || !strings.Contains(status, "运行中") {
		t.Fatalf("status = %q, %v", status, ok)
	}
}

func TestLoginStartURLSplitAcrossWrites(t *testing.T) {
	t.Parallel()
	m := testLoginManager(t)
	out, err := m.Start(context.Background(), "k", loginScript(t, "printf 'https://auth.op'; sleep 0.2; printf 'enai.com/x\\n'; sleep 30"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "https://auth.openai.com/x") {
		t.Fatalf("output = %q", out)
	}
}

func TestLoginStartReturnsAfterPromptWait(t *testing.T) {
	t.Parallel()
	m := testLoginManager(t)
	m.promptWait = time.Second
	start := time.Now()
	out, err := m.Start(context.Background(), "k", loginScript(t, "echo waiting; sleep 30"))
	if err != nil {
		t.Fatal(err)
	}
	// Under load the echo may land after promptWait; only the return time is
	// asserted here, the output is still collected for status.
	if elapsed := time.Since(start); elapsed < m.promptWait || elapsed > 3*time.Second {
		t.Fatalf("returned after %v (output %q)", elapsed, out)
	}
	waitLoginStatus(t, m, "k", "waiting")
}

func TestLoginStartProcessExits(t *testing.T) {
	t.Parallel()
	m := testLoginManager(t)
	out, err := m.Start(context.Background(), "k", loginScript(t, "echo bad; exit 3"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "bad") {
		t.Fatalf("output = %q", out)
	}
	waitLoginStatus(t, m, "k", "退出码 3")
}

func TestLoginStartStripsANSI(t *testing.T) {
	t.Parallel()
	m := testLoginManager(t)
	out, err := m.Start(context.Background(), "k", loginScript(t, `printf '\033[94mhttps://auth.openai.com/y\033[0m\n'; sleep 30`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "https://auth.openai.com/y") || strings.Contains(out, "\x1b") {
		t.Fatalf("output = %q", out)
	}
}

func TestLoginRestartKillsPrevious(t *testing.T) {
	t.Parallel()
	m := testLoginManager(t)
	m.promptWait = 100 * time.Millisecond
	first := loginScript(t, "echo one; sleep 30")
	if _, err := m.Start(context.Background(), "k", first); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(context.Background(), "k", loginScript(t, "echo two; sleep 30")); err != nil {
		t.Fatal(err)
	}
	if first.ProcessState == nil {
		t.Fatal("previous login process still running")
	}
}

func TestLoginKeysIsolated(t *testing.T) {
	t.Parallel()
	m := testLoginManager(t)
	m.promptWait = 100 * time.Millisecond
	for _, key := range []string{"a", "b"} {
		if _, err := m.Start(context.Background(), key, loginScript(t, "echo "+key+"; sleep 30")); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"a", "b"} {
		if status, _ := m.Status(key); !strings.Contains(status, "运行中") {
			t.Fatalf("%s status = %q", key, status)
		}
	}
}

func TestLoginOutputCapped(t *testing.T) {
	t.Parallel()
	m := testLoginManager(t)
	m.promptWait = 500 * time.Millisecond
	out, err := m.Start(context.Background(), "k", loginScript(t, "i=0; while [ $i -lt 2000 ]; do printf '%0100d\\n' 0; i=$((i+1)); done; sleep 30"))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > loginOutputCap {
		t.Fatalf("returned %d bytes", len(out))
	}
	m.mu.Lock()
	n := m.logins["k"].out.Len()
	m.mu.Unlock()
	if n > loginOutputCap {
		t.Fatalf("buffered %d bytes", n)
	}
}

func TestLoginTimeoutKills(t *testing.T) {
	t.Parallel()
	m := testLoginManager(t)
	m.timeout = 300 * time.Millisecond
	m.promptWait = 100 * time.Millisecond
	if _, err := m.Start(context.Background(), "k", loginScript(t, "echo x; sleep 30")); err != nil {
		t.Fatal(err)
	}
	waitLoginStatus(t, m, "k", "已退出")
}

func TestLoginCloseUnblocksStart(t *testing.T) {
	t.Parallel()
	m := newLoginManager()
	m.promptWait = 10 * time.Second
	cmd := loginScript(t, "sleep 30")
	done := make(chan error, 1)
	go func() {
		_, err := m.Start(context.Background(), "k", cmd)
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	m.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Start still blocked after Close")
	}
	if _, err := m.Start(context.Background(), "k", loginScript(t, "echo y")); err == nil {
		t.Fatal("Start after Close should fail")
	}
}

func TestLoginStatusUnknownKey(t *testing.T) {
	t.Parallel()
	if _, ok := testLoginManager(t).Status("none"); ok {
		t.Fatal("unknown key reported a login")
	}
}

func testLoginRuntime(t *testing.T, cfg Config, sb capsandbox.Service) *Runtime {
	t.Helper()
	cfg.SetDefaults()
	ctx, cancel := context.WithCancel(context.Background())
	rt := &Runtime{
		id: cfg.ID, cfg: cfg, workspace: rtworkspace.Static(t.TempDir()),
		sandbox: sb, logins: newLoginManager(), processCtx: ctx, processCancel: cancel,
	}
	t.Cleanup(func() {
		for _, hook := range rt.ShutdownHooks() {
			hook()
		}
	})
	return rt
}

func findLoginCommand(rt *Runtime) agentkit.Command {
	for _, cmd := range rt.Commands() {
		if strings.HasSuffix(cmd.Name(), "-login") {
			return cmd
		}
	}
	return nil
}

func TestCommandsIncludeLoginWhenConfigured(t *testing.T) {
	t.Parallel()
	rt := testLoginRuntime(t, Config{ID: "Codex", Command: []string{"x"}, Login: LoginConfig{Command: []string{"/bin/true"}}}, capsandbox.Disabled())
	cmd := findLoginCommand(rt)
	if cmd == nil || cmd.Name() != "acp-codex-login" {
		t.Fatalf("login command = %v", cmd)
	}
	plain := testLoginRuntime(t, Config{ID: "Codex", Command: []string{"x"}}, capsandbox.Disabled())
	if len(plain.Commands()) != 1 || findLoginCommand(plain) != nil {
		t.Fatal("login command contributed without login.command")
	}
}

func TestLoginCommandUsesSandboxAndEnv(t *testing.T) {
	t.Parallel()
	script := loginScript(t, `echo https://auth.openai.com/z; echo "home=$CODEX_HOME"; sleep 30`).Args[1]
	rec := &agenttest.RecordingSandbox{WrappedArgv: []string{"/bin/sh", script}}
	login := []string{"codex", "login", "--device-auth"}
	rt := testLoginRuntime(t, Config{ID: "codex", Command: []string{"x"}, Login: LoginConfig{Command: login}, Env: map[string]string{"CODEX_HOME": "/h"}}, rec)
	cmd := findLoginCommand(rt)
	out, err := cmd.CommandExec(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "https://auth.openai.com/z") || !strings.Contains(out, "/acp-codex-login status") {
		t.Fatalf("output = %q", out)
	}
	if call, ok := rec.LastWrapCall(); !ok || !slices.Equal(call.Inner, login) {
		t.Fatalf("wrap call = %+v", rec.Calls)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		status, err := cmd.CommandExec(context.Background(), "status")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(status, "运行中") && strings.Contains(status, "home=/h") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status = %q", status)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestLoginCommandStatusWithoutLogin(t *testing.T) {
	t.Parallel()
	rt := testLoginRuntime(t, Config{ID: "codex", Command: []string{"x"}, Login: LoginConfig{Command: []string{"/bin/true"}}}, capsandbox.Disabled())
	out, err := findLoginCommand(rt).CommandExec(adminCtx(), "status")
	if err != nil || !strings.Contains(out, "没有进行中的登录") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestLoginCommandMissingCLI(t *testing.T) {
	t.Parallel()
	rt := testLoginRuntime(t, Config{ID: "codex", Command: []string{"x"}, Login: LoginConfig{Command: []string{"/nonexistent/codex"}}}, capsandbox.Disabled())
	_, err := findLoginCommand(rt).CommandExec(adminCtx(), "")
	if err == nil || !strings.Contains(err.Error(), "loginCommand") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoginCommandUnknownArgs(t *testing.T) {
	t.Parallel()
	rt := testLoginRuntime(t, Config{ID: "codex", Command: []string{"x"}, Login: LoginConfig{Command: []string{"/bin/true"}}}, capsandbox.Disabled())
	_, err := findLoginCommand(rt).CommandExec(adminCtx(), "foo")
	if err == nil || !strings.Contains(err.Error(), "status") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoginCommandSanitizer(t *testing.T) {
	t.Parallel()
	rt := testLoginRuntime(t, Config{ID: "codex", Command: []string{"x"}, Login: LoginConfig{Command: []string{"/bin/true"}}}, capsandbox.Disabled())
	s, ok := findLoginCommand(rt).(agentkit.CommandLogSanitizer)
	if !ok {
		t.Fatal("login command does not sanitize args")
	}
	for in, want := range map[string]string{"": "", "status": "status", "abc-123": "[redacted]"} {
		if got := s.SanitizeArgsForLog(in); got != want {
			t.Errorf("SanitizeArgsForLog(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLoginStartWaitsForCodeAfterURL(t *testing.T) {
	t.Parallel()
	m := testLoginManager(t)
	out, err := m.Start(context.Background(), "k", loginScript(t, "echo 'https://auth.openai.com/codex/device'; sleep 0.3; echo 'Enter this one-time code ABCD-EFGHI'; sleep 30"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "ABCD-EFGHI") {
		t.Fatalf("output = %q", out)
	}
}

func TestLoginCommandReportsEarlyFailure(t *testing.T) {
	t.Parallel()
	script := loginScript(t, "echo 'bwrap: execvp codex: No such file or directory'; exit 1").Args[1]
	rec := &agenttest.RecordingSandbox{WrappedArgv: []string{"/bin/sh", script}}
	rt := testLoginRuntime(t, Config{ID: "codex", Command: []string{"x"}, Login: LoginConfig{Command: []string{"codex", "login"}}}, rec)
	out, err := findLoginCommand(rt).CommandExec(context.Background(), "")
	if err == nil {
		t.Fatalf("early failure reported as success: %q", out)
	}
	for _, want := range []string{"退出码 1", "execvp codex", "loginCommand"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}

func adminCtx() context.Context {
	return context.WithValue(context.Background(), agentkit.KeyIsAdmin, true)
}

func TestLoginCommandRequiresAdminWithoutSandbox(t *testing.T) {
	t.Parallel()
	rt := testLoginRuntime(t, Config{ID: "codex", Command: []string{"x"}, Login: LoginConfig{Command: []string{"/bin/true"}}}, capsandbox.Disabled())
	for _, args := range []string{"", "status"} {
		_, err := findLoginCommand(rt).CommandExec(context.Background(), args)
		if err == nil || !strings.Contains(err.Error(), "仅管理员") {
			t.Fatalf("args %q: err = %v", args, err)
		}
	}
}

func TestLoginStartSkipsNpmURLs(t *testing.T) {
	t.Parallel()
	m := testLoginManager(t)
	out, err := m.Start(context.Background(), "k", loginScript(t, "echo 'npm warn deprecated x: see https://docs.npmjs.com/x'; sleep 1.5; echo 'https://auth.openai.com/codex/device'; echo 'ABCD-EFGHI'; sleep 30"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "auth.openai.com") || !strings.Contains(out, "ABCD-EFGHI") {
		t.Fatalf("output = %q", out)
	}
}

// pastedCodeLogin stands in for `claude auth login`: it prints the link, reads
// the pasted code, echoes it back and succeeds only for want.
func pastedCodeLogin(t *testing.T, want string) []string {
	t.Helper()
	script := loginScript(t, `echo "If the browser didn't open, visit:"
echo "https://claude.ai/oauth/authorize?code=true&state=s"
printf 'Paste code here if prompted > '
read code
echo "received $code"
[ "$code" = "`+want+`" ] && exit 0
echo "invalid code $code"
exit 3`).Args[1]
	return []string{"/bin/sh", script}
}

func TestLoginCommandSubmitsPastedCode(t *testing.T) {
	t.Parallel()
	const code = "abcd1234#state99"
	rt := testLoginRuntime(t, Config{ID: "claude", Command: []string{"x"}, Login: LoginConfig{Command: pastedCodeLogin(t, code), Input: LoginInputStdin}}, capsandbox.Disabled())
	cmd := findLoginCommand(rt)
	out, err := cmd.CommandExec(adminCtx(), "")
	if err != nil || !strings.Contains(out, "claude.ai/oauth/authorize") || !strings.Contains(out, "/acp-claude-login <授权页面显示的授权码>") {
		t.Fatalf("start: out=%q err=%v", out, err)
	}
	out, err = cmd.CommandExec(adminCtx(), code)
	if err != nil || !strings.Contains(out, "登录成功") {
		t.Fatalf("submit: out=%q err=%v", out, err)
	}
	status, err := cmd.CommandExec(adminCtx(), "status")
	if err != nil || !strings.Contains(status, "退出码 0") {
		t.Fatalf("status: %q err=%v", status, err)
	}
	for _, part := range []string{"abcd1234", "state99"} {
		if strings.Contains(status, part) {
			t.Fatalf("status leaks the pasted code: %q", status)
		}
	}
}

func TestLoginCommandReportsRejectedCode(t *testing.T) {
	t.Parallel()
	rt := testLoginRuntime(t, Config{ID: "claude", Command: []string{"x"}, Login: LoginConfig{Command: pastedCodeLogin(t, "right-code"), Input: LoginInputStdin}}, capsandbox.Disabled())
	cmd := findLoginCommand(rt)
	if _, err := cmd.CommandExec(adminCtx(), ""); err != nil {
		t.Fatal(err)
	}
	_, err := cmd.CommandExec(adminCtx(), "wrong-code")
	if err == nil || !strings.Contains(err.Error(), "退出码 3") || !strings.Contains(err.Error(), "/acp-claude-login") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "wrong-code") {
		t.Fatalf("error leaks the pasted code: %v", err)
	}
}

func TestLoginCommandSubmitNeedsRunningLogin(t *testing.T) {
	t.Parallel()
	rt := testLoginRuntime(t, Config{ID: "claude", Command: []string{"x"}, Login: LoginConfig{Command: []string{"/bin/true"}, Input: LoginInputStdin}}, capsandbox.Disabled())
	_, err := findLoginCommand(rt).CommandExec(adminCtx(), "abcd1234")
	if err == nil || !strings.Contains(err.Error(), "先执行 /acp-claude-login") {
		t.Fatalf("err = %v", err)
	}
	_, err = findLoginCommand(rt).CommandExec(adminCtx(), "two words")
	if err == nil || !strings.Contains(err.Error(), "用法") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoginSubmitStillRunning(t *testing.T) {
	t.Parallel()
	m := testLoginManager(t)
	m.submitWait = 200 * time.Millisecond
	if _, err := m.Start(context.Background(), "k", loginScript(t, "echo https://claude.ai/x; read code; sleep 30")); err != nil {
		t.Fatal(err)
	}
	_, _, exited, err := m.Submit(context.Background(), "k", "abcd1234")
	if err != nil || exited {
		t.Fatalf("exited=%v err=%v", exited, err)
	}
}

func TestLoginCommandDeviceFlowRejectsCode(t *testing.T) {
	t.Parallel()
	rt := testLoginRuntime(t, Config{ID: "codex", Command: []string{"x"}, Login: LoginConfig{Command: []string{"/bin/true"}}}, capsandbox.Disabled())
	_, err := findLoginCommand(rt).CommandExec(adminCtx(), "abcd1234")
	if err == nil || !strings.Contains(err.Error(), "不需要提交授权码") || strings.Contains(err.Error(), "<授权码>") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoginCommandStatusCommandVerifies(t *testing.T) {
	t.Parallel()
	loggedIn := filepath.Join(t.TempDir(), "signed-in")
	status := []string{"/bin/sh", "-c", "test -f " + loggedIn}
	login := pastedCodeLogin(t, "abcd1234")
	rt := testLoginRuntime(t, Config{ID: "claude", Command: []string{"x"},
		Login: LoginConfig{Command: login, Input: LoginInputStdin, StatusCommand: status}}, capsandbox.Disabled())
	cmd := findLoginCommand(rt)
	out, err := cmd.CommandExec(adminCtx(), "status")
	if err != nil || !strings.Contains(out, "登录状态：未登录") {
		t.Fatalf("status before: out=%q err=%v", out, err)
	}
	if _, err := cmd.CommandExec(adminCtx(), ""); err != nil {
		t.Fatal(err)
	}
	// The CLI exits 0 but the status command still reports signed out.
	if _, err := cmd.CommandExec(adminCtx(), "abcd1234"); err == nil || !strings.Contains(err.Error(), "状态检查未通过") {
		t.Fatalf("submit err = %v", err)
	}
	if err := os.WriteFile(loggedIn, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = cmd.CommandExec(adminCtx(), "status")
	if err != nil || !strings.Contains(out, "登录状态：已登录") {
		t.Fatalf("status after: out=%q err=%v", out, err)
	}
}

func TestLoginConfigValidate(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cfg  Config
		want string
	}{
		"device":      {Config{Command: []string{"x"}, Login: LoginConfig{Command: []string{"y"}}}, ""},
		"stdin":       {Config{Command: []string{"x"}, Login: LoginConfig{Command: []string{"y"}, Input: "stdin", Timeout: "10m"}}, ""},
		"bad input":   {Config{Command: []string{"x"}, Login: LoginConfig{Command: []string{"y"}, Input: "tty"}}, "login.input"},
		"bad timeout": {Config{Command: []string{"x"}, Login: LoginConfig{Command: []string{"y"}, Timeout: "soon"}}, "login.timeout"},
		"no command":  {Config{Command: []string{"x"}, Login: LoginConfig{Input: "stdin"}}, "login requires command"},
	} {
		err := tc.cfg.Validate()
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
	if got := (LoginConfig{Timeout: "10m"}).timeout(); got != 10*time.Minute {
		t.Fatalf("timeout = %v", got)
	}
	if got := (LoginConfig{}).timeout(); got != loginTimeout {
		t.Fatalf("default timeout = %v", got)
	}
}

func TestRedactLoginCodePieces(t *testing.T) {
	t.Parallel()
	out := redactLoginCode("got abcdefgh1234#statexyz99 and abcdefgh1234 then statexyz99 / ab", "abcdefgh1234#statexyz99")
	if strings.Contains(out, "abcdefgh1234") || strings.Contains(out, "statexyz99") || !strings.Contains(out, "ab") {
		t.Fatalf("out = %q", out)
	}
}

func TestLoginSubmitOncePerProcess(t *testing.T) {
	t.Parallel()
	m := testLoginManager(t)
	m.settle = time.Millisecond
	m.submitWait = 50 * time.Millisecond
	ctx := t.Context()
	start := func() {
		t.Helper()
		if _, err := m.Start(ctx, "k", loginScript(t, "echo https://example.org/auth; read code; echo received-$code; sleep 30")); err != nil {
			t.Fatal(err)
		}
	}
	start()
	for _, bad := range []string{"", "a b", "a\nb", strings.Repeat("a", loginCodeMax+1)} {
		if _, _, _, err := m.Submit(ctx, "k", bad); !errors.Is(err, errInvalidLoginCode) {
			t.Fatalf("invalid input: %v", err)
		}
	}
	results := make(chan error, 2)
	for _, code := range []string{"first-code", "second-code"} {
		go func() { _, _, _, err := m.Submit(ctx, "k", code); results <- err }()
	}
	a, b := <-results, <-results
	if a == nil {
		a, b = b, a
	}
	if !errors.Is(a, errLoginSubmitted) || b != nil {
		t.Fatalf("concurrent submit: %v, %v", a, b)
	}
	status := waitLoginStatus(t, m, "k", "received-")
	if !strings.Contains(status, "received-[code]") || strings.Contains(status, "first-code") || strings.Contains(status, "second-code") {
		t.Fatal("authorization code not redacted")
	}
	start()
	if _, _, _, err := m.Submit(ctx, "k", "new-code"); err != nil {
		t.Fatal(err)
	}
}
