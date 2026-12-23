package acpremote

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/lengzhao/agentkit"
)

// promptWatch belongs to one prompt attempt. The timer is only a wakeup:
// always recheck under the same lock as updates, including a stale tick.
type promptWatch struct {
	mu              sync.Mutex
	last            time.Time
	tools           map[acp.ToolCallId]bool
	approvals       int
	expired, unsafe bool
}

func (w *promptWatch) update(u acp.SessionUpdate) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var id acp.ToolCallId
	var status acp.ToolCallStatus
	switch {
	case u.ToolCall != nil:
		id, status = u.ToolCall.ToolCallId, u.ToolCall.Status
	case u.ToolCallUpdate != nil:
		id = u.ToolCallUpdate.ToolCallId
		if u.ToolCallUpdate.Status != nil {
			status = *u.ToolCallUpdate.Status
		}
	case u.AgentMessageChunk != nil || u.AgentThoughtChunk != nil || u.Plan != nil:
		w.last = time.Now()
		return
	default:
		return
	}
	if status == acp.ToolCallStatusCompleted || status == acp.ToolCallStatusFailed {
		delete(w.tools, id)
	} else if u.ToolCall != nil || status != "" {
		if w.tools == nil {
			w.tools = make(map[acp.ToolCallId]bool)
		}
		w.tools[id] = true
	}
	w.unsafe = w.unsafe || w.expired
	w.last = time.Now()
}

func (w *promptWatch) approval(delta int) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if delta > 0 && w.expired {
		w.unsafe = true
		return false
	}
	w.approvals += delta
	w.unsafe = w.unsafe || w.expired
	w.last = time.Now()
	return true
}

func (w *promptWatch) remaining(now time.Time, limit time.Duration) (time.Duration, time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.tools) > 0 || w.approvals > 0 {
		return limit, w.last
	}
	left := limit - now.Sub(w.last)
	if left <= 0 {
		w.expired = true
	}
	return left, w.last
}

type promptResult struct {
	resp acpPromptResponse
	err  error
}

func (b *bridge) awaitPrompt(ctx context.Context, session acp.SessionId, watch *promptWatch, done <-chan promptResult) (promptResult, bool) {
	limit, grace, _ := b.cfg.watchTimeouts()
	var tick <-chan time.Time
	var timer *time.Timer
	if limit > 0 {
		timer = time.NewTimer(limit)
		defer timer.Stop()
		tick = timer.C
	}
	for {
		select {
		case <-ctx.Done():
			_ = b.cancel(context.Background(), session)
			return promptResult{err: ctx.Err()}, false
		case result := <-done:
			return result, false
		case <-tick:
			left, last := watch.remaining(time.Now(), limit)
			if left > 0 {
				timer.Reset(left)
				continue
			}
			select {
			case result := <-done:
				return result, false
			default:
			}
			slog.Warn("acp-remote: prompt stalled", "session", session, "last_progress", last, "timeout", limit)
			return b.cancelStalled(ctx, session, grace, done)
		}
	}
}

// The SDK can block writing to a full pipe even with a deadline. Closing
// the owned process group unblocks the writer. Join it before reattaching.
func (b *bridge) cancelStalled(ctx context.Context, session acp.SessionId, grace time.Duration, done <-chan promptResult) (promptResult, bool) {
	proc := b.proc.Load()
	if proc == nil {
		return promptResult{err: fmt.Errorf("ACP disappeared during timeout")}, false
	}
	cancelCtx, stop := context.WithTimeout(ctx, grace)
	defer stop()
	sent := make(chan error, 1)
	go func() { sent <- proc.conn.Cancel(cancelCtx, acp.CancelNotification{SessionId: session}) }()
	var result promptResult
	gotResult := false
	for {
		select {
		case err := <-sent:
			sent = nil
			if err != nil {
				slog.Warn("acp-remote: cancel failed", "session", session, "err", err)
			}
		case result = <-done:
			gotResult = true
			done = nil
		case <-cancelCtx.Done():
			b.releaseSubprocess()
			if sent != nil {
				<-sent
			}
			if !gotResult {
				result = <-done
			}
			if ctx.Err() != nil {
				return promptResult{err: ctx.Err()}, false
			}
			if result.err == nil && result.resp.stopReason != "cancelled" {
				return result, false
			}
			if !groupExited(proc.cmd) {
				return promptResult{err: fmt.Errorf("ACP timeout: process group exit unconfirmed")}, false
			}
			slog.Warn("acp-remote: stalled process group exited", "session", session)
			return result, true
		}
		if gotResult && sent == nil {
			if result.err == nil && result.resp.stopReason == "cancelled" {
				slog.Info("acp-remote: stalled prompt acknowledged cancellation", "session", session)
				return result, true
			}
			return result, false
		}
	}
}

func (a *Runtime) recoverPrompt(ctx context.Context, b *bridge, sessionID agentkit.SessionID, remote acp.SessionId) error {
	// Bound reconnect and native resume, without binding the new process's
	// lifetime to the handshake. Parent cancellation always takes priority.
	limit, _, _ := b.cfg.watchTimeouts()
	if ctx.Value(subprocessContextKey{}) == nil {
		ctx = context.WithValue(ctx, subprocessContextKey{}, ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if err := b.contextMu.Lock(ctx); err != nil {
		return err
	}
	defer b.contextMu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Never create a replacement session or replay the user's original request.
	if remote == "" {
		return fmt.Errorf("missing ACP session id")
	}
	_, err := b.openSession(ctx, sessionID, a.id, nil, true, remote)
	if ctx.Err() != nil {
		b.releaseSubprocess()
		return ctx.Err()
	}
	return err
}
