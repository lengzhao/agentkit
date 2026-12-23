package acpremote

import (
	"context"
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/cap/permission"
	"github.com/lengzhao/agentkit/testing/agenttest"
)

func TestWatchDisabled(t *testing.T) {
	b := &bridge{cfg: Config{PromptIdleTimeout: "0"}}
	done := make(chan promptResult, 1)
	done <- promptResult{resp: acpPromptResponse{stopReason: "end_turn"}}
	result, retry := b.awaitPrompt(t.Context(), "remote", &promptWatch{}, done)
	if retry || result.err != nil || result.resp.stopReason != "end_turn" {
		t.Fatal(result, retry)
	}
	limit, _, err := b.cfg.watchTimeouts()
	if err != nil || limit != 0 {
		t.Fatal(limit, err)
	}
}

func TestWatchTiming(t *testing.T) {
	idle, grace, err := (Config{}).watchTimeouts()
	if err != nil || idle != 10*time.Minute || grace != 15*time.Second {
		t.Fatal(idle, grace, err)
	}
	for _, cfg := range []Config{{PromptIdleTimeout: "-1s"}, {CancelGrace: "0"}, {PromptIdleTimeout: "invalid"}} {
		if _, _, err := cfg.watchTimeouts(); err == nil {
			t.Fatal(cfg)
		}
	}
	w := &promptWatch{}
	for _, id := range []acp.ToolCallId{"a", "b"} {
		w.update(acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{ToolCallId: id}})
	}
	check := func() {
		t.Helper()
		if left, _ := w.remaining(time.Now().Add(6*time.Hour), idle); left != idle {
			t.Fatal("timed out with a pending operation")
		}
	}
	check()
	for i, id := range []acp.ToolCallId{"b", "a"} {
		status := []acp.ToolCallStatus{acp.ToolCallStatusFailed, acp.ToolCallStatusCompleted}[i]
		w.update(acp.SessionUpdate{ToolCallUpdate: &acp.SessionToolCallUpdate{ToolCallId: id, Status: &status}})
		if i == 0 {
			check()
		}
	}
	if left, _ := w.remaining(w.last.Add(idle-time.Second), idle); left != time.Second {
		t.Fatal(left)
	}
	w.update(acp.SessionUpdate{AgentThoughtChunk: &acp.SessionUpdateAgentThoughtChunk{}})
	if left, _ := w.remaining(w.last.Add(idle), idle); left > 0 {
		t.Fatal("stalled prompt not detected")
	}
	w.approval(1)
	if !w.unsafe || w.approvals != 0 {
		t.Fatal("approval raced cancellation")
	}
}

type waitingBroker struct{ started, release chan struct{} }

func (b waitingBroker) Await(ctx context.Context, req permission.Request) (permission.Result, error) {
	close(b.started)
	select {
	case <-ctx.Done():
		return permission.Result{}, ctx.Err()
	case <-b.release:
		return permission.Result{Allow: false}, nil
	}
}
func TestWatchPermission(t *testing.T) {
	broker := waitingBroker{make(chan struct{}), make(chan struct{})}
	w := &promptWatch{}
	b := &bridge{}
	c := &bridgeClient{bridge: b}
	b.setTurn(turnState{watch: w, ctx: context.WithValue(t.Context(), agentkit.KeySessionControl, broker), proc: &subprocess{client: c}})
	done := make(chan struct{})
	go func() { defer close(done); _, _ = c.RequestPermission(t.Context(), permissionRequestWithReject()) }()
	select {
	case <-broker.started:
	case <-time.After(time.Second):
		t.Fatal("approval never requested")
	}
	left, _ := w.remaining(time.Now().Add(24*time.Hour), time.Minute)
	close(broker.release)
	<-done
	if left <= 0 || w.approvals != 0 {
		t.Fatal("approval timed out or remained pending")
	}
	if left, _ = w.remaining(w.last.Add(time.Second), time.Minute); left != 59*time.Second {
		t.Fatal(left)
	}
}

func TestWatchPeer(t *testing.T) {
	mode := os.Getenv("ACP_WATCH_MODE")
	if mode == "" {
		return
	}
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	record := func(s string) {
		f, err := os.OpenFile("calls", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			os.Exit(1)
		}
		_, _ = f.WriteString(s + " ")
		_ = f.Close()
	}
	var pending json.RawMessage
	resumed := false
	reply := func(id json.RawMessage, result any) {
		_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	for {
		var r struct {
			ID     json.RawMessage
			Method string
			Params json.RawMessage
		}
		if in.Decode(&r) != nil {
			os.Exit(0)
		}
		switch r.Method {
		case "initialize":
			reply(r.ID, map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{}})
		case "session/new":
			record("new")
			reply(r.ID, map[string]string{"sessionId": "original"})
		case "session/resume":
			record("resume")
			if mode == "silent" {
				continue
			}
			if mode == "reject" {
				_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": r.ID, "error": map[string]any{"code": -32600, "message": "unavailable"}})
				continue
			}
			resumed = true
			reply(r.ID, map[string]any{})
		case "session/prompt":
			if strings.Contains(string(r.Params), "original-action") {
				record("work")
			} else {
				record("continue")
			}
			if mode == "tool" {
				for _, update := range []string{`{"sessionUpdate":"tool_call","toolCallId":"x","title":"long","status":"in_progress"}`, `{"sessionUpdate":"tool_call_update","toolCallId":"x","status":"completed"}`} {
					_ = out.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "original", "update": json.RawMessage(update)}})
					if strings.Contains(update, "in_progress") {
						time.Sleep(850 * time.Millisecond)
					}
				}
			}
			if resumed || mode == "tool" || (mode == "soft" && pending != nil) {
				reply(r.ID, map[string]string{"stopReason": "end_turn"})
			}
			pending = r.ID
		case "session/cancel":
			record("cancel")
			if mode == "finished" {
				reply(pending, map[string]string{"stopReason": "end_turn"})
			}
			if mode == "soft" || mode == "twice" {
				reply(pending, map[string]string{"stopReason": "cancelled"})
			}
		}
	}
}

func TestWatchRecovery(t *testing.T) {
	for _, tc := range []struct{ mode, calls, wantErr string }{
		{"soft", "new work cancel continue", ""},
		{"tool", "new work", ""},
		{"hard", "new work cancel resume continue", ""},
		{"finished", "new work cancel", ""},
		{"silent", "new work cancel resume", "deadline exceeded"},
		{"reject", "new work cancel resume", "cannot resume"},
		{"twice", "new work cancel continue cancel", "recovery stopped"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.Contains(tc.calls, "resume") {
				t.Skip("requires process groups")
			}
			dir := t.TempDir()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ag, err := New(Config{
				ID: "acp", Command: []string{exe, "-test.run=^TestWatchPeer$"}, Cwd: dir,
				Env:               map[string]string{"ACP_WATCH_MODE": tc.mode},
				PromptIdleTimeout: "350ms", CancelGrace: "200ms", ReleaseSubprocessAfterTurn: true,
			}, Deps{Workspace: &stubWorkspace{}, FS: bindTestFS(t, dir), Telemetry: mustToolkit(t)})
			if err != nil {
				t.Fatal(err)
			}
			defer releaseSessionBridge(t, ag.(*Runtime), "watch")
			ctx, cancel := context.WithTimeout(agenttest.TurnContext("watch", "acp"), 12*time.Second)
			defer cancel()
			err = ag.RunTurn(ctx, agentkit.TurnInput{Message: agentkit.ModelMessage{Role: "user", Content: []agentkit.ContentPart{{Type: "text", Text: "original-action"}}}, Emit: func(context.Context, agentkit.OutboundEvent) error { return nil }})
			calls, _ := os.ReadFile(dir + "/calls")
			if strings.TrimSpace(string(calls)) != tc.calls || (err != nil) != (tc.wantErr != "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("calls=%s err=%v", calls, err)
			}
		})
	}
}
