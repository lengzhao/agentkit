package acpclient

import (
	"context"
	"errors"
	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/runtime/rctx"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	capacp "github.com/lengzhao/agentkit/cap/acp"
)

type fakeRestoreConn struct {
	resumeErr error
	loadErr   error
}

func (f *fakeRestoreConn) ResumeSession(context.Context, acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	if f.resumeErr != nil {
		return acp.ResumeSessionResponse{}, f.resumeErr
	}
	return acp.ResumeSessionResponse{}, nil
}

func (f *fakeRestoreConn) LoadSession(context.Context, acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	if f.loadErr != nil {
		return acp.LoadSessionResponse{}, f.loadErr
	}
	return acp.LoadSessionResponse{}, nil
}

func TestRestorerSkip(t *testing.T) {
	t.Parallel()
	r := NewRestorer(StrategySkip)
	ok, err := r.Restore(context.Background(), &fakeRestoreConn{}, capacp.SessionRestoreParams{})
	if err != nil || ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
}

func TestRestorerResumeSuccess(t *testing.T) {
	t.Parallel()
	r := NewRestorer(StrategyResume)
	ok, err := r.Restore(context.Background(), &fakeRestoreConn{}, capacp.SessionRestoreParams{ACPSessionID: "s1"})
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
}

func TestRestorerAutoPrefersResumeWhenAdvertised(t *testing.T) {
	t.Parallel()
	r := NewRestorer(StrategyAuto)
	caps := acp.AgentCapabilities{
		LoadSession: true,
		SessionCapabilities: acp.SessionCapabilities{
			Resume: &acp.SessionResumeCapabilities{},
		},
	}
	conn := &fakeRestoreConn{loadErr: acp.NewInvalidParams("should not call load")}
	ok, err := r.Restore(context.Background(), conn, capacp.SessionRestoreParams{
		ACPSessionID:      "s1",
		AgentCapabilities: caps,
	})
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
}

func TestRestorerCursorUsesLoad(t *testing.T) {
	t.Parallel()
	r := NewRestorer(StrategyCursor)
	conn := &fakeRestoreConn{resumeErr: acp.NewMethodNotFound(acp.AgentMethodSessionResume)}
	ok, err := r.Restore(context.Background(), conn, capacp.SessionRestoreParams{ACPSessionID: "s1"})
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
}

func TestRestorerAutoFallsBackToLoad(t *testing.T) {
	t.Parallel()
	r := NewRestorer(StrategyAuto)
	caps := acp.AgentCapabilities{LoadSession: true}
	ok, err := r.Restore(context.Background(), &fakeRestoreConn{}, capacp.SessionRestoreParams{
		ACPSessionID:      "s1",
		AgentCapabilities: caps,
	})
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
}

func TestTaskloomRestoreDoesNotForkBusySession(t *testing.T) {
	ctx := rctx.WithRoute(t.Context(), agentkit.RouteRef{Platform: "taskloom"})
	for _, reason := range []string{"session in use by another Codex client", "peer disconnected", "unauthorized", "unknown failure", "session not found"} {
		conn := &fakeRestoreConn{resumeErr: errors.New(reason)}
		ok, err := NewRestorer(StrategyResume).Restore(ctx, conn, capacp.SessionRestoreParams{})
		if ok || (err == nil) != (reason == "session not found") {
			t.Fatal(reason, ok, err)
		}
	}
}

func TestRestoreActiveWriter(t *testing.T) {
	ctx := rctx.WithRoute(t.Context(), agentkit.RouteRef{Platform: "taskloom"})
	params := capacp.SessionRestoreParams{
		AgentID: "custom-runner", ACPSessionID: "s1",
		AgentCapabilities: acp.AgentCapabilities{
			LoadSession:         true,
			SessionCapabilities: acp.SessionCapabilities{Resume: &acp.SessionResumeCapabilities{}},
		},
	}
	for _, tc := range []struct {
		thread, reason string
		code           int
		fallback       bool
	}{
		{"s1", "thread_active_writer", -32600, true},
		{"s2", "thread_active_writer", -32600, false},
		{"s1", "other", -32600, false},
		{"s1", "thread_active_writer", -32603, false},
	} {
		rpc := &acp.RequestError{Code: tc.code, Data: map[string]any{"reason": tc.reason, "threadId": tc.thread}}
		// A successful load would incorrectly reattach to the occupied thread.
		ok, err := NewRestorer(StrategyAuto).Restore(ctx, &fakeRestoreConn{resumeErr: rpc}, params)
		if ok || (err == nil) != tc.fallback {
			t.Errorf("%+v: restored=%v err=%v", tc, ok, err)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	rpc := &acp.RequestError{Code: -32600, Data: map[string]any{"reason": "thread_active_writer", "threadId": "s1"}}
	if ok, err := NewRestorer(StrategyLoad).Restore(cancelled, &fakeRestoreConn{loadErr: rpc}, params); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled restore: %v, %v", ok, err)
	}
}
