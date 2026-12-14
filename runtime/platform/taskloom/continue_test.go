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

func TestTurnEndingUndeliveredIsContinued(t *testing.T) {
	f := newFake()
	f.commit("A", "alice", "comment", "please do A")
	p, c, ev := started(t, f, "A")

	f.add("A", commitView{Author: "bot", Kind: "comment", Body: "progress: half done", Files: []string{"log"}})
	end(t, p, ev, capsession.TurnEndData{Steps: 3})
	poll(t, p)
	if len(p.queue) != 0 {
		t.Fatal("continued before the delay")
	}
	c.advance(119 * time.Second)
	poll(t, p)
	if len(p.queue) != 0 {
		t.Fatal("continued before the delay")
	}
	c.advance(time.Second)
	ev2, text := next(t, p, 1)
	if !strings.Contains(text, "自动续跑（第 1 次）") || !strings.Contains(text, "任务 A") || !strings.Contains(text, "read_task") || !strings.Contains(text, "ask") {
		t.Fatalf("continuation text: %q", text)
	}
	if rctx.ResolveEnvelope(ev2, rctx.RoutePolicy{}).Conversation != rctx.ResolveEnvelope(ev, rctx.RoutePolicy{}).Conversation {
		t.Fatal("continuation must go to the task's own session")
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

func TestIdleTurnsBackOffThenPause(t *testing.T) {
	f := newFake()
	p, c, ev := started(t, f, "A")
	f.commit("A", "bot", "question", "which network?")
	delays := []time.Duration{}
	for i := 0; i < 4; i++ {
		end(t, p, ev, capsession.TurnEndData{})
		poll(t, p)
		due := p.tasks["A"].cont.due
		if due.IsZero() {
			break
		}
		delays = append(delays, due.Sub(c.now()))
		c.advance(due.Sub(c.now()))
		var text string
		if ev, text = next(t, p, 1); text == "" {
			t.Fatalf("round %d not continued", i+1)
		}
	}
	// Turn 1 made progress (120s); idle turns then double: 240s, 480s; the third idle turn pauses.
	want := []time.Duration{120 * time.Second, 240 * time.Second, 480 * time.Second}
	if len(delays) != len(want) {
		t.Fatalf("delays %v, want %v", delays, want)
	}
	for i := range want {
		if delays[i] != want[i] {
			t.Fatalf("delays %v, want %v", delays, want)
		}
	}
	if !p.tasks["A"].cont.paused {
		t.Fatal("not paused after three idle turns")
	}
	c.advance(24 * time.Hour)
	if _, text := next(t, p, 2); text != "" {
		t.Fatalf("woke while paused: %q", text)
	}

	// Someone writes: an ordinary wake, and continuation starts over.
	f.commit("A", "alice", "comment", "any news?")
	ev, text := next(t, p, 2)
	if !strings.Contains(text, "any news?") {
		t.Fatalf("ordinary wake: %q", text)
	}
	end(t, p, ev, capsession.TurnEndData{})
	poll(t, p)
	if st := p.tasks["A"].cont; st.paused || st.due.IsZero() {
		t.Fatalf("continuation did not start over: %+v", st)
	}
}

func TestProgressKeepsBaseDelayUntilRoundLimit(t *testing.T) {
	f := newFake()
	p, c, ev := started(t, f, "A")
	p.cfg.ContinueMaxRounds = 3
	rounds := 0
	for i := 0; i < 10; i++ {
		f.add("A", commitView{Author: "bot", Kind: "comment", Body: "report", Files: []string{"f1"}})
		end(t, p, ev, capsession.TurnEndData{})
		poll(t, p)
		due := p.tasks["A"].cont.due
		if due.IsZero() {
			break
		}
		if d := due.Sub(c.now()); d != 120*time.Second {
			t.Fatalf("progress should keep the base delay, got %v", d)
		}
		c.advance(due.Sub(c.now()))
		var text string
		if ev, text = next(t, p, 1); text == "" {
			t.Fatal("not continued")
		}
		rounds++
	}
	if rounds != 3 || !p.tasks["A"].cont.paused {
		t.Fatalf("rounds %d paused %v, want 3 rounds then pause", rounds, p.tasks["A"].cont.paused)
	}
}

// A blocked task whose Agent only writes "still waiting" each round must not
// keep continuing until the round limit: bare comments are not progress.
func TestBareCommentsAreNotProgress(t *testing.T) {
	f := newFake()
	p, c, ev := started(t, f, "A")
	turns := 0
	for i := 0; i < 10; i++ {
		f.commit("A", "bot", "comment", "仍在等待……")
		end(t, p, ev, capsession.TurnEndData{Steps: 2})
		poll(t, p)
		turns++
		due := p.tasks["A"].cont.due
		if due.IsZero() {
			break
		}
		c.advance(due.Sub(c.now()))
		var text string
		if ev, text = next(t, p, 1); text == "" {
			t.Fatal("not continued")
		}
	}
	if turns != 3 || !p.tasks["A"].cont.paused {
		t.Fatalf("turns %d paused %v, want pause after 3 bare-comment turns", turns, p.tasks["A"].cont.paused)
	}
}

func TestAdvances(t *testing.T) {
	for _, tc := range []struct {
		c    commitView
		want bool
	}{
		{commitView{Kind: "comment", Body: "still waiting"}, false},
		{commitView{Kind: "comment", Files: []string{"f"}}, true},
		{commitView{Kind: "comment", Links: []struct{ URL string }{{URL: "https://x"}}}, true},
		{commitView{Kind: "question"}, true},
		{commitView{Kind: "result"}, true},
	} {
		if got := advances(tc.c); got != tc.want {
			t.Errorf("advances(%+v) = %v, want %v", tc.c, got, tc.want)
		}
	}
}

func TestCancelledTurnIsNotContinuedFailedCountsIdle(t *testing.T) {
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
	st := p.tasks["A"].cont
	if st.idle != 1 || st.due.Sub(c.now()) != 240*time.Second {
		t.Fatalf("failed turn should count as idle: %+v", st)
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
	if _, text := next(t, p, 1); !strings.Contains(text, "自动续跑") {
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
