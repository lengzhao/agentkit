package acpremote

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/runtime/rctx"
	"github.com/lengzhao/agentkit/runtime/session/sessevents"
	"github.com/lengzhao/agentkit/runtime/session/sessstore"
	rtworkspace "github.com/lengzhao/agentkit/runtime/workspace"
	"github.com/lengzhao/agentkit/testing/agenttest"
)

// TestAccountPeer is an ACP peer recording the account env it started with.
func TestAccountPeer(t *testing.T) {
	record := os.Getenv("AGENTKIT_ACCOUNT_RECORD")
	if record == "" {
		return
	}
	dec, enc := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	for {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if dec.Decode(&req) != nil {
			os.Exit(0)
		}
		var result any
		switch req.Method {
		case "initialize":
			f, err := os.OpenFile(record, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
			if err != nil {
				os.Exit(2)
			}
			_, _ = f.WriteString(os.Getenv("ACCT_HOME") + "\n")
			_ = f.Close()
			result = map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{}}
		case "session/new":
			result = map[string]any{"sessionId": "peer"}
		case "session/prompt":
			result = map[string]any{"stopReason": "end_turn"}
		default:
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "unsupported"}})
			continue
		}
		_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}
}

// Each turn's CLI runs with its account's env; switching accounts restarts it.
func TestAccountBindingPerTurn(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	accounts := filepath.Join(root, "accounts")
	record := filepath.Join(root, "init.txt")
	exe, _ := os.Executable()
	ws := rtworkspace.Static(root)
	store, err := sessstore.NewStore(sessstore.StoreConfig{Dir: "sessions"}, sessstore.StoreDeps{Workspace: ws})
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		ID: "test", Command: []string{exe, "-test.run=^TestAccountPeer$"}, Cwd: root,
		Env:     map[string]string{"AGENTKIT_ACCOUNT_RECORD": record, "ACCT_HOME": "shared"},
		Account: AccountConfig{Root: accounts, MetadataKey: "uap.accountRef", Env: map[string]string{"ACCT_HOME": "{dir}/codex"}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ag, err := New(cfg, Deps{Workspace: ws, FS: bindTestFS(t, root), SessionStore: store, SessionEvents: sessevents.Default, Telemetry: mustToolkit(t)})
	if err != nil {
		t.Fatal(err)
	}
	a := ag.(*Runtime)
	t.Cleanup(func() { a.pool.Close() })
	base, cancel := context.WithTimeout(agenttest.TurnContext("acct-session", "test"), 15*time.Second)
	defer cancel()
	run := func(ref string) {
		t.Helper()
		ctx := base
		if ref != "" {
			ctx = rctx.WithContextMetadata(base, map[string]any{"uap.accountRef": ref})
		}
		if err := a.RunTurn(ctx, agentkit.TurnInput{Message: agentkit.ModelMessage{Role: "user", Content: []agentkit.ContentPart{{Type: "text", Text: "hi"}}}, Emit: func(context.Context, agentkit.OutboundEvent) error { return nil }}); err != nil {
			t.Fatal(err)
		}
	}
	run("acct-a")
	run("acct-a")
	run("acct-b")
	run("")
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Fields(string(raw))
	want := []string{filepath.Join(accounts, "acct-a", "codex"), filepath.Join(accounts, "acct-b", "codex"), "shared"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("CLI starts = %v, want %v", got, want)
	}
	if fi, err := os.Stat(filepath.Join(accounts, "acct-a")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("account dir: %v %v", fi, err)
	}
}

func TestAccountRefValidation(t *testing.T) {
	c := AccountConfig{Root: t.TempDir(), Env: map[string]string{"X": "{dir}"}}
	for _, bad := range []string{"../x", "a/b", ".hidden", "a..b", strings.Repeat("x", 200)} {
		ctx := rctx.WithContextMetadata(context.Background(), map[string]any{"accountRef": bad})
		if _, err := c.accountFor(ctx); err == nil {
			t.Fatalf("ref %q accepted", bad)
		}
	}
	if acct, err := c.accountFor(context.Background()); err != nil || acct.ref != "" {
		t.Fatalf("no ref: %+v %v", acct, err)
	}
	for _, cfg := range []AccountConfig{{Root: "rel/dir", Env: map[string]string{"X": "y"}}, {Root: "/abs"}, {Env: map[string]string{"X": "y"}}} {
		if cfg.validate() == nil {
			t.Fatalf("config %+v accepted", cfg)
		}
	}
}

// An account login runs in that account's directory (bound into the sandbox),
// keyed per account, and needs no admin: it replaces no shared credentials.
func TestAccountLogin(t *testing.T) {
	t.Parallel()
	accounts := t.TempDir()
	script := loginScript(t, `echo https://auth.openai.com/z; echo "home=$CODEX_HOME"; sleep 30`).Args[1]
	rec := &agenttest.RecordingSandbox{WrappedArgv: []string{"/bin/sh", script}}
	rt := testLoginRuntime(t, Config{
		ID: "codex", Command: []string{"x"}, Env: map[string]string{"CODEX_HOME": "/shared"},
		Login:   LoginConfig{Command: []string{"codex", "login", "--device-auth"}},
		Account: AccountConfig{Root: accounts, Env: map[string]string{"CODEX_HOME": "{dir}/codex"}},
	}, rec)
	ctx := rctx.WithContextMetadata(context.Background(), map[string]any{"accountRef": "team-a-1"})
	cmd := findLoginCommand(rt)
	if _, err := cmd.CommandExec(ctx, ""); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(accounts, "team-a-1")
	call, _ := rec.LastWrapCall()
	if len(call.Binds) != 1 || call.Binds[0].Path != dir || !call.Binds[0].Writable {
		t.Fatalf("binds = %+v", call.Binds)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		status, err := cmd.CommandExec(ctx, "status")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(status, "home="+dir+"/codex") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status = %q", status)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Another account has no pending login of its own.
	other := rctx.WithContextMetadata(context.Background(), map[string]any{"accountRef": "team-b-1"})
	if out, err := cmd.CommandExec(other, "status"); err != nil || !strings.Contains(out, "没有进行中的登录") {
		t.Fatalf("other account: %q %v", out, err)
	}
}
