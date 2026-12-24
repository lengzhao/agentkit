package taskloom

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	capsession "github.com/lengzhao/agentkit/cap/session"
	"github.com/lengzhao/agentkit/runtime/rctx"
)

func TestEndDurableWithoutPoll(t *testing.T) {
	for _, tc := range []struct {
		name string
		data capsession.TurnEndData
		want string
	}{
		{"normal", capsession.TurnEndData{}, "checking"},
		{"cancel", capsession.TurnEndData{Cancelled: true}, "stopped"},
		{"shutdown", capsession.TurnEndData{Cancelled: true, StopReason: "shutdown"}, "interrupted"},
		{"failure", capsession.TurnEndData{Failed: true}, "retry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.set(func() { forMe("A")(f) })
			p := newTestPlatform(t, f)
			p.cfg.StateDir = t.TempDir()
			ev, _ := next(t, p, 1)
			f.set(func() { f.down = true })
			end(t, p, ev, tc.data)
			check := func() {
				t.Helper()
				b, err := os.ReadFile(p.journal)
				var page journalPage
				if err != nil || json.Unmarshal(b, &page) != nil || page.Tasks["A"].Status != tc.want {
					t.Fatalf("expected %s: %s %v", tc.want, b, err)
				}
			}
			check()
			if err := p.persist(); err != nil {
				t.Fatal(err)
			}
			check()
			f.set(func() { f.down = false })
			q := newPlatform(p.cfg, p.api)
			if err := q.start(t.Context()); err != nil || q.tasks["A"].work.Status != tc.want {
				t.Fatal(err, q.tasks)
			}
		})
	}
}

func TestInterruptedReminderRecovery(t *testing.T) {
	for _, mode := range []string{"live", "legacy", "withdrawn", "superseded", "pruned", "ordinary"} {
		t.Run(mode, func(t *testing.T) {
			f := newFake()
			f.set(func() { forMe("A")(f) })
			p := newTestPlatform(t, f)
			p.cfg.StateDir = t.TempDir()
			next(t, p, 1)
			e := change{TaskID: "A", Kind: "task.reminder", Sequence: 1, Action: "ready"}
			if mode == "ordinary" {
				e.Kind = "task.changed"
			}
			f.set(func() {
				f.events = []change{e}
				switch mode {
				case "withdrawn":
					f.inbox = nil
				case "superseded":
					f.events[0].Action = ""
				case "pruned":
					f.floor = 1
				}
			})
			if mode != "live" {
				p.state("A").work = workState{Status: "interrupted", Sequence: 1}
				p.cursor = "1"
				if err := p.persist(); err != nil {
					t.Fatal(err)
				}
			}
			q := newPlatform(p.cfg, p.api)
			if err := q.start(t.Context()); err != nil {
				t.Fatal(err)
			}
			if mode == "live" {
				q.routeChange(e)
				q.routeChange(e)
			}
			if err := q.checkpoint(t.Context(), "1"); err != nil {
				t.Fatal(err)
			}
			if mode == "legacy" || mode == "live" {
				if len(q.queue) != 1 || !strings.Contains(q.queue[0].ev.Message.Content[0].Text, "read_task") {
					t.Fatal(q.queue)
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				if _, err := q.Receive(ctx); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					q = newPlatform(p.cfg, p.api)
					if err := q.start(ctx); err != nil {
						t.Fatal(err)
					}
					if err := q.checkpoint(ctx, "1"); err != nil {
						t.Fatal(err)
					}
					if len(q.queue) > 0 || q.state("A").work.Status != "interrupted" {
						t.Fatal("duplicate recovery")
					}
				}
			} else if len(q.queue) > 0 {
				t.Fatal("invalid wake", q.queue)
			}
		})
	}
}

func TestRotationPreservesFeedAndMCP(t *testing.T) {
	f := newFake()
	f.set(func() { forMe("A")(f) })
	api := newTestPlatform(t, f).api
	auth := "Bearer s"
	h, err := NewWithAuthorizationSource(Config{BaseURL: api.base}, func() (string, error) { return auth, nil })
	if err != nil {
		t.Fatal(err)
	}
	p := h.(*Platform)
	ev, _ := next(t, p, 1)
	auth = "Bearer second"
	f.set(func() { f.auth = auth })
	poll(t, p)
	ctx := rctx.ApplyEnvelopeToContext(t.Context(), ev.Envelope)
	servers, err := p.SessionMCPServers(ctx)
	if err != nil || len(servers) != 1 || servers[0].HTTP.Headers["Authorization"] != auth || p.state("A").work.Status != "running" {
		t.Fatal("rotation lost active task or MCP", err)
	}
}
