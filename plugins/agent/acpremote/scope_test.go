package acpremote

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lengzhao/agentkit"
	capacp "github.com/lengzhao/agentkit/cap/acp"
	"github.com/lengzhao/agentkit/runtime/rctx"
	"github.com/lengzhao/agentkit/runtime/session/sessevents"
	"github.com/lengzhao/agentkit/runtime/session/sessstore"
	rtworkspace "github.com/lengzhao/agentkit/runtime/workspace"
	"github.com/lengzhao/agentkit/testing/agenttest"
)

// TestScopePeer is an ACP peer recording the scope env it started with.
func TestScopePeer(t *testing.T) {
	record := os.Getenv("AGENTKIT_SCOPE_RECORD")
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
			_, _ = f.WriteString(os.Getenv("FIXED_HOME") + "\n")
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

// Changing scope restarts the CLI with unchanged env.
func TestScopeBindingPerTurn(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	record := filepath.Join(root, "init.txt")
	exe, _ := os.Executable()
	ws := rtworkspace.Static(root)
	store, err := sessstore.NewStore(sessstore.StoreConfig{Dir: "sessions"}, sessstore.StoreDeps{Workspace: ws})
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		ID: "test", Command: []string{exe, "-test.run=^TestScopePeer$"}, Cwd: root,
		Env:             map[string]string{"AGENTKIT_SCOPE_RECORD": record, "FIXED_HOME": "shared"},
		ProcessScopeKey: "scope",
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ag, err := New(cfg, Deps{SessionRestore: rejectScopeRestore{}, Workspace: ws, FS: bindTestFS(t, root), SessionStore: store, SessionEvents: sessevents.Default, Telemetry: mustToolkit(t)})
	if err != nil {
		t.Fatal(err)
	}
	a := ag.(*Runtime)
	t.Cleanup(func() { a.pool.Close() })
	base, cancel := context.WithTimeout(agenttest.TurnContext("scope-session", "test"), 15*time.Second)
	defer cancel()
	run := func(ref string) {
		t.Helper()
		ctx := base
		if ref != "" {
			ctx = rctx.WithContextMetadata(base, map[string]any{"scope": ref})
		}
		if err := a.RunTurn(ctx, agentkit.TurnInput{Message: agentkit.ModelMessage{Role: "user", Content: []agentkit.ContentPart{{Type: "text", Text: "hi"}}}, Emit: func(context.Context, agentkit.OutboundEvent) error { return nil }}); err != nil {
			t.Fatal(err)
		}
	}
	run("scope-a")
	run("scope-a")
	run("scope-b")
	run("")
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Fields(string(raw))
	want := []string{"shared", "shared", "shared"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("CLI starts = %v, want %v", got, want)
	}
}

func TestScopeLogin(t *testing.T) {
	t.Parallel()

	script := loginScript(t, `echo https://auth.openai.com/z; echo "home=$CODEX_HOME"; sleep 30`).Args[1]
	rec := &agenttest.RecordingSandbox{WrappedArgv: []string{"/bin/sh", script}}
	rt := testLoginRuntime(t, Config{
		ID: "codex", Command: []string{"x"}, Env: map[string]string{"CODEX_HOME": "/shared"},
		Login:           LoginConfig{Command: []string{"codex", "login", "--device-auth"}},
		ProcessScopeKey: "scope",
	}, rec)
	ctx := rctx.WithContextMetadata(context.Background(), map[string]any{"scope": "team-a-1"})
	cmd := findLoginCommand(rt)
	if _, err := cmd.CommandExec(ctx, ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		status, err := cmd.CommandExec(ctx, "status")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(status, "home=/shared") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status = %q", status)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Another scope has no pending login of its own.
	other := rctx.WithContextMetadata(context.Background(), map[string]any{"scope": "team-b-1"})
	if out, err := cmd.CommandExec(other, "status"); err != nil || !strings.Contains(out, "没有进行中的登录") {
		t.Fatalf("other scope: %q %v", out, err)
	}
}

type rejectScopeRestore struct{}

func (rejectScopeRestore) Restore(context.Context, capacp.SessionRestoreConn, capacp.SessionRestoreParams) (bool, error) {
	return false, fmt.Errorf("unexpected native restore across scopes")
}
