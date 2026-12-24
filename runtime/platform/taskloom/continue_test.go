package taskloom

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lengzhao/agentkit"
	capsession "github.com/lengzhao/agentkit/cap/session"
	"github.com/lengzhao/agentkit/runtime/rctx"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }
func withClock(p *Platform) *clock {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	p.now = c.now
	return c
}
func forMe(ids ...string) func(*fakeTaskloom) {
	return func(f *fakeTaskloom) { f.inbox = rows(ids...) }
}

func rows(ids ...string) []pending {
	out := make([]pending, 0, len(ids))
	for _, id := range ids {
		out = append(out, pending{TaskID: id, Title: "T" + id, NextActor: "assignee", ForMe: true})
	}
	return out
}

// end reports the turn of a wake as ended, as the runner does through Send.
func end(t *testing.T, p *Platform, ev agentkit.MessageEvent, d capsession.TurnEndData) {
	t.Helper()
	raw, _ := json.Marshal(d)
	if err := p.Send(context.Background(), agentkit.OutboundEvent{Route: ev.Envelope.Route, Type: agentkit.EventTurnEnd, Data: raw}); err != nil {
		t.Fatal(err)
	}
}

// poll runs one poll without returning an event.
func poll(t *testing.T, p *Platform) {
	t.Helper()
	if err := p.step(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func started(t *testing.T, f *fakeTaskloom, ids ...string) (*Platform, *clock, agentkit.MessageEvent) {
	t.Helper()
	f.set(func() { forMe(ids...)(f) })
	p := newTestPlatform(t, f)
	c := withClock(p)
	ev, text := next(t, p, 1)
	if text == "" {
		t.Fatal("no first wake")
	}
	return p, c, ev
}

func TestTurnEndingUndeliveredGetsBoundedContinuation(t *testing.T) {
	f := newFake()
	f.commit("A", "alice", "comment", "please do A")
	p, c, ev := started(t, f, "A")

	f.add("A", commitView{Author: "bot", Kind: "comment", Body: "progress: half done", Files: []string{"log"}})
	end(t, p, ev, capsession.TurnEndData{Steps: 3})
	poll(t, p)
	if len(p.queue) != 0 {
		t.Fatal("continued before the delay")
	}
	c.advance(p.poll - time.Second)
	poll(t, p)
	if len(p.queue) != 0 {
		t.Fatal("continued before the delay")
	}
	c.advance(time.Second)
	ev2, text := next(t, p, 1)
	if !strings.Contains(text, "收尾提醒") || !strings.Contains(text, "任务 A") || !strings.Contains(text, "read_task") || !strings.Contains(text, "ask") {
		t.Fatalf("continuation text: %q", text)
	}
	if rctx.ResolveEnvelope(ev2, rctx.RoutePolicy{}).Conversation != rctx.ResolveEnvelope(ev, rctx.RoutePolicy{}).Conversation {
		t.Fatal("reminder changed conversation")
	}
	end(t, p, ev2, capsession.TurnEndData{})
	poll(t, p)
	for _, delay := range []time.Duration{2 * time.Minute, 4 * time.Minute} {
		c.advance(delay - time.Second)
		poll(t, p)
		if len(p.queue) != 0 {
			t.Fatal("premature continuation")
		}
		c.advance(time.Second)
		follow, msg := next(t, p, 1)
		if !strings.Contains(msg, "子代理") || !strings.Contains(msg, "read_task") {
			t.Fatalf("missing continuation: %q", msg)
		}
		end(t, p, follow, capsession.TurnEndData{})
		poll(t, p)
	}
	c.advance(time.Hour)
	poll(t, p)
	if len(p.queue) > 0 || p.tasks["A"].work.Status != "unfinished" {
		t.Fatal("reminder repeated", p.tasks["A"].work)
	}
}

func TestNotContinuedWhenNoLongerWaitingOnAgent(t *testing.T) {
	for name, inbox := range map[string][]pending{
		"delivered (reviewer)": {{TaskID: "A", NextActor: "reviewer"}},
		"asked a person":       {{TaskID: "A", NextActor: "addressee"}},
		"blocked on subtasks":  {{TaskID: "A"}},
		"gone":                 nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			p, c, ev := started(t, f, "A")
			f.commit("A", "bot", "result", "done")
			f.set(func() { f.inbox = inbox })
			end(t, p, ev, capsession.TurnEndData{})
			poll(t, p)
			c.advance(time.Hour)
			if _, text := next(t, p, 2); text != "" {
				t.Fatalf("continued: %q", text)
			}
			// Waiting on the Agent again (e.g. sent back) wakes it the ordinary way.
			f.set(func() {
				forMe("A")(f)
				f.events = append(f.events, change{TaskID: "A", Kind: "task.changed"})
			})
			if _, text := next(t, p, 2); !strings.Contains(text, "任务 A") || strings.Contains(text, "自动续跑") {
				t.Fatalf("re-entry wake: %q", text)
			}
		})
	}
}

func TestCancelledTurnIsNotContinuedFailedBacksOff(t *testing.T) {
	f := newFake()
	p, c, ev := started(t, f, "A")
	end(t, p, ev, capsession.TurnEndData{Cancelled: true})
	poll(t, p)
	c.advance(time.Hour)
	if _, text := next(t, p, 2); text != "" {
		t.Fatalf("cancelled turn continued: %q", text)
	}

	f.commit("A", "alice", "comment", "retry please")
	ev, _ = next(t, p, 2)
	f.commit("A", "bot", "result", "trying")
	end(t, p, ev, capsession.TurnEndData{Failed: true})
	poll(t, p)
	st := p.tasks["A"].work
	if st.Retries != 1 || st.Due.Sub(c.now()) != 10*time.Second {
		t.Fatalf("failed turn should back off: %+v", st)
	}
}

func TestNoContinuationWhileQueuedOrRunning(t *testing.T) {
	f := newFake()
	p, c, ev := started(t, f, "A")
	end(t, p, ev, capsession.TurnEndData{})
	poll(t, p)
	// Someone writes before the continuation is due: the ordinary wake wins.
	f.commit("A", "alice", "comment", "one more thing")
	poll(t, p)
	c.advance(time.Hour)
	poll(t, p)
	if len(p.queue) != 1 || strings.Contains(p.queue[0].ev.Message.Content[0].Text, "自动续跑") {
		t.Fatalf("queue: %d", len(p.queue))
	}
	ev, _ = next(t, p, 1) // the turn is now running
	c.advance(time.Hour)
	poll(t, p)
	if len(p.queue) != 0 {
		t.Fatal("continued while its turn runs")
	}
}

func TestContinuationOff(t *testing.T) {
	f := newFake()
	f.set(func() { forMe("A")(f) })
	srvP := newTestPlatform(t, f)
	srvP.cfg.ContinueAfterSeconds = -1
	c := withClock(srvP)
	ev, _ := next(t, srvP, 1)
	end(t, srvP, ev, capsession.TurnEndData{})
	poll(t, srvP)
	c.advance(time.Hour)
	if _, text := next(t, srvP, 2); text != "" {
		t.Fatalf("continued with continuation off: %q", text)
	}
}

func TestPrefixedChannelMatchesTask(t *testing.T) {
	f := newFake()
	p, c, _ := started(t, f, "A")
	route := rctx.BuildSessionRoute(agentkit.SessionRouteInput{Platform: platformID, ChannelID: "b90c-A"})
	raw, _ := json.Marshal(capsession.TurnEndData{})
	_ = p.Send(context.Background(), agentkit.OutboundEvent{Route: route, Type: agentkit.EventTurnEnd, Data: raw})
	poll(t, p)
	c.advance(time.Hour)
	if _, text := next(t, p, 1); !strings.Contains(text, "收尾提醒") {
		t.Fatalf("prefixed channel not matched: %q", text)
	}
}

func TestSendConcurrentWithReceive(t *testing.T) {
	f := newFake()
	p, _, ev := started(t, f, "A")
	raw, _ := json.Marshal(capsession.TurnEndData{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = p.Send(context.Background(), agentkit.OutboundEvent{Route: ev.Envelope.Route, Type: agentkit.EventTurnEnd, Data: raw})
		}()
	}
	for i := 0; i < 8; i++ {
		poll(t, p)
	}
	wg.Wait()
	poll(t, p)
}

func TestConfigValidatesContinuation(t *testing.T) {
	for _, tc := range []struct {
		cfg Config
		ok  bool
	}{
		{Config{BaseURL: "http://x"}, true},
		{Config{BaseURL: "http://x", ContinueAfterSeconds: -1}, true},
		{Config{BaseURL: "http://x", ContinueAfterSeconds: -2}, false},
		{Config{BaseURL: "http://x", ContinueMaxIdle: -1}, false},
		{Config{BaseURL: "http://x", ContinueMaxRounds: -1}, false},
	} {
		tc.cfg.SetDefaults()
		if err := tc.cfg.Validate(); (err == nil) != tc.ok {
			t.Fatalf("%+v: err=%v", tc.cfg, err)
		}
	}
}

func TestNewActionFeedDeduplicatesAndStops(t *testing.T) {
	f := newFake()
	p := newTestPlatform(t, f)
	e := change{TaskID: "A", Kind: "task.changed", Sequence: 7, Action: "ready"}
	p.routeChange(e)
	p.routeChange(e)
	e.Sequence++
	p.routeChange(e)
	if len(p.queue) != 1 {
		t.Fatal(len(p.queue))
	}
	e.Action = "stop"
	e.Sequence++
	p.routeChange(e)
	p.routeChange(change{TaskID: "A", Action: "ready", Sequence: 8})
	if len(p.queue) != 0 || p.tasks["A"].work.Status != "stopped" {
		t.Fatal("stale delivery after stop")
	}
}
func TestRecoveryJournal(t *testing.T) {
	f := newFake()
	p, c, ev := started(t, f, "A")
	p.cfg.StateDir = t.TempDir()
	p.journal = p.cfg.StateDir + "/cursor"
	end(t, p, ev, capsession.TurnEndData{Failed: true})
	poll(t, p)
	for _, delay := range []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute} {
		c.advance(delay)
		ev, text := next(t, p, 2)
		if !strings.Contains(text, "上次执行异常") {
			t.Fatal(text)
		}
		end(t, p, ev, capsession.TurnEndData{Failed: true})
		poll(t, p)
	}
	if p.tasks["A"].work.Status != "failed" || len(p.queue) != 0 {
		t.Fatal("retry budget")
	}
}
func TestRestartDoesNotReplayRunningOrHandled(t *testing.T) {
	f := newFake()
	f.set(func() { forMe("A", "B")(f) })
	p := newTestPlatform(t, f)
	p.cfg.StateDir = t.TempDir()
	ev, _ := next(t, p, 1)
	end(t, p, ev, capsession.TurnEndData{Cancelled: true})
	poll(t, p)
	next(t, p, 1)
	q := newPlatform(p.cfg, p.api)
	if err := q.start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(q.queue) != 0 || q.tasks["A"].work.Status != "stopped" || q.tasks["B"].work.Status != "interrupted" {
		t.Fatal(q.tasks, q.queue)
	}
}

func TestHumanWaitWithdrawsQueuedWake(t *testing.T) {
	p := newTestPlatform(t, newFake())
	p.routeChange(change{TaskID: "A", Sequence: 1, Action: "ready"})
	p.routeChange(change{TaskID: "A", Sequence: 2, Action: "update", Reason: "task.wait"})
	if p.queuedFor("A") || p.state("A").work.Status != "waiting" {
		t.Fatal("waiting task remains scheduled")
	}
}

func TestRevokedQueuedTask(t *testing.T) {
	f := newFake()
	p := newTestPlatform(t, f)
	f.set(func() { f.gone["A"] = true })
	p.routeChange(change{TaskID: "A", Sequence: 1, Action: "ready"})
	if err := p.applyPage(context.Background(), changePage{Cursor: "2", Changes: []change{{Kind: "access.changed", Sequence: 2}}}); err != nil {
		t.Fatal(err)
	}
	if p.queuedFor("A") || p.state("A").work.Status != "stopped" {
		t.Fatal("revoked wake still scheduled")
	}
}
func TestRepeatedStopKeepsSingleControl(t *testing.T) {
	p, _, _ := started(t, newFake(), "A")
	for i := int64(100); i < 102; i++ {
		p.routeChange(change{TaskID: "A", Sequence: i, Action: "stop"})
	}
	if len(p.queue) != 1 {
		t.Fatalf("stop events left=%d", len(p.queue))
	}
}
func TestRestartOutsideInboxPreservesInterruption(t *testing.T) {
	f := newFake()
	f.set(func() { forMe("A")(f) })
	p := newTestPlatform(t, f)
	p.cfg.StateDir = t.TempDir()
	next(t, p, 1)
	f.set(func() { f.inbox = nil })
	q := newPlatform(p.cfg, p.api)
	if err := q.start(context.Background()); err != nil {
		t.Fatal(err)
	}
	q.routeChange(change{TaskID: "A", Sequence: 100, Action: "ready", Reason: "wait.released"})
	if q.queuedFor("A") {
		t.Fatalf("unknown execution replayed, status=%s", q.state("A").work.Status)
	}
}
func TestUnauthorizedTurnEndDoesNotRetry(t *testing.T) {
	p, _, ev := started(t, newFake(), "A")
	end(t, p, ev, capsession.TurnEndData{Failed: true, StopReason: "unauthorized"})
	if err := p.recoverEnds(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p.state("A").work.Status != "failed" {
		t.Fatal("auth failure retried")
	}
}

func TestReadyCannotBypassBackoff(t *testing.T) {
	p, _, ev := started(t, newFake(), "A")
	end(t, p, ev, capsession.TurnEndData{Failed: true})
	poll(t, p)
	before := p.state("A").work
	p.routeChange(change{TaskID: "A", Sequence: 12, Action: "ready"})
	after := p.state("A").work
	if after.Status != "retry" || after.Retries != 1 || after.Due != before.Due || p.queuedFor("A") {
		t.Fatal(after)
	}
}
func TestStopRequiresConfirmation(t *testing.T) {
	p, _, ev := started(t, newFake(), "A")
	p.routeChange(change{TaskID: "A", Sequence: 10, Action: "stop"})
	if p.state("A").work.Status != "stopping" {
		t.Fatal("premature stop")
	}
	next(t, p, 1)
	end(t, p, ev, capsession.TurnEndData{Cancelled: true})
	poll(t, p)
	if p.state("A").work.Status != "stopped" {
		t.Fatal("stop unconfirmed")
	}
}

func TestExplicitWaitOutsideInbox(t *testing.T) {
	f := newFake()
	p, c, ev := started(t, f, "A")
	f.set(func() { f.inbox = nil; f.waitingTask = "A" })
	end(t, p, ev, capsession.TurnEndData{})
	poll(t, p)
	c.advance(time.Hour)
	poll(t, p)
	if w := p.state("A").work; !w.Waiting || w.Status != "waiting" || p.queuedFor("A") {
		t.Fatal(w)
	}
}
func TestErrorCannotConfirmStop(t *testing.T) {
	p, _, ev := started(t, newFake(), "A")
	p.routeChange(change{TaskID: "A", Sequence: 11, Action: "stop"})
	p.Send(context.Background(), agentkit.OutboundEvent{Route: ev.Envelope.Route, Type: "error", Data: json.RawMessage(`{"error":"connection lost"}`)})
	poll(t, p)
	if p.state("A").work.Status != "stopping" {
		t.Fatal("transport error confirmed stop")
	}
}

func sendRunnerError(t *testing.T, p *Platform, ev agentkit.MessageEvent, message string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"error": message})
	if err := p.Send(context.Background(), agentkit.OutboundEvent{Route: ev.Envelope.Route, Type: "error", Data: raw}); err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleThenRunnerErrorUsesOneBudget(t *testing.T) {
	for _, marked := range []bool{false, true} {
		p, c, ev := started(t, newFake(), "A")
		p.cfg.StateDir = t.TempDir()
		p.journal = p.cfg.StateDir + "/cursor"
		for i, delay := range []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 0} {
			end(t, p, ev, capsession.TurnEndData{Steps: 1, Failed: marked})
			poll(t, p)
			sendRunnerError(t, p, ev, "acp session/prompt: peer disconnected")
			poll(t, p)
			w := p.tasks["A"].work
			if delay == 0 {
				if w.Status != "failed" || p.queuedFor("A") {
					t.Fatalf("retry budget: %+v", w)
				}
				break
			}
			if w.Status != "retry" || w.Retries != i+1 || w.Due.Sub(c.now()) != delay {
				t.Fatalf("attempt %d marked %v: %+v", i, marked, w)
			}
			c.advance(delay)
			ev, _ = next(t, p, 2)
		}
	}
}

func TestPolicyRefusalStopsAutomaticRetry(t *testing.T) {
	for _, marked := range []bool{false, true} {
		p, c, ev := started(t, newFake(), "A")
		end(t, p, ev, capsession.TurnEndData{Steps: 1, Failed: marked})
		sendRunnerError(t, p, ev, `acp session/prompt: {"code":-32603,"data":{"codexErrorInfo": "cyberPolicy"}}`)
		poll(t, p)
		c.advance(time.Hour)
		poll(t, p)
		if p.tasks["A"].work.Status != "failed" || p.queuedFor("A") {
			t.Fatal(p.tasks["A"].work)
		}
	}
}

func TestPolicyRefusalIgnoresMessageText(t *testing.T) {
	if policyRefusal(`acp session/prompt: {"data":{"codexErrorInfo":"other","message":"cyberPolicy"}}`) {
		t.Fatal("message treated as policy code")
	}
}
