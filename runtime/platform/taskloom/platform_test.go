package taskloom

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/runtime/rctx"
)

// fakeTaskloom serves the read endpoints the adapter uses from mutable state.
type fakeTaskloom struct {
	mu             sync.Mutex
	down           bool
	waitingTask    string
	events         []change
	inbox          []pending
	commits        map[string][]commitView
	gone           map[string]bool
	role           string
	goal, criteria string
	auth           string
	floor          int      // cursors below this were cleaned up: 409 resync_required
	reads          []string // task view requests, path and query
}

func newFake() *fakeTaskloom {
	return &fakeTaskloom{commits: map[string][]commitView{}, gone: map[string]bool{}, auth: "Bearer s"}
}

func (f *fakeTaskloom) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		http.Error(w, "down", http.StatusBadGateway)
		return
	}
	if r.Header.Get("Authorization") != f.auth {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/v1")
	write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case path == "/me":
		write(viewer{Tenant: "t", Subject: "bot", Kind: "agent", Prompt: f.role})
	case path == "/changes":
		from := 0
		if c := r.URL.Query().Get("cursor"); c != "" {
			n, err := strconv.Atoi(c)
			if err != nil {
				http.Error(w, "bad cursor", http.StatusBadRequest)
				return
			}
			from = n
			if from < f.floor {
				w.WriteHeader(http.StatusConflict)
				write(map[string]string{"Code": "resync_required"})
				return
			}
		} else {
			from = len(f.events)
		}
		write(changePage{Changes: f.events[from:], Cursor: strconv.Itoa(len(f.events))})
	case path == "/tasks":
		if r.URL.Query().Get("mine") != "true" {
			http.Error(w, "only mine", http.StatusBadRequest)
			return
		}
		rows := []listRow{}
		for _, it := range f.inbox {
			var row listRow
			row.Task.ID, row.Task.Title, row.NextActor, row.ForMe = it.TaskID, it.Title, it.NextActor, it.ForMe
			rows = append(rows, row)
		}
		write(rows)
	case strings.HasPrefix(path, "/tasks/"):
		id := strings.Split(path, "/")[2]
		f.reads = append(f.reads, r.URL.RequestURI())
		if f.gone[id] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		// Like Taskloom: the newest page (or the one before ?before=) in
		// ascending order; one extra commit tells whether older ones exist.
		before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
		var page []commitView
		for _, c := range f.commits[id] {
			if before == 0 || c.Sequence < before {
				page = append(page, c)
			}
		}
		d := taskDetail{}
		d.Task.Goal, d.Task.Criteria = f.goal, f.criteria
		d.Task.ID, d.Task.Title = id, "title "+id
		if len(page) > 100 {
			page, d.Earlier = page[len(page)-100:], true
		}
		d.Commits = page
		if f.waitingTask == id {
			write(struct {
				taskDetail
				Wait struct{}
			}{taskDetail: d})
			return
		}
		write(d)
	default:
		http.NotFound(w, r)
	}
}

var seq int64

func (f *fakeTaskloom) commit(task, author, kind, body string) {
	f.add(task, commitView{Author: author, Kind: kind, Body: body})
}

func (f *fakeTaskloom) add(task string, c commitView) {
	f.mu.Lock()
	defer f.mu.Unlock()
	seq++
	c.ID, c.Sequence = "c"+strconv.FormatInt(seq, 10), seq
	f.commits[task] = append(f.commits[task], c)
	f.events = append(f.events, change{TaskID: task, Kind: "task.changed"})
}

func (f *fakeTaskloom) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func newTestPlatform(t *testing.T, f *fakeTaskloom) *Platform {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	cfg := Config{BaseURL: srv.URL + "/v1"}
	cfg.SetDefaults()
	p := newPlatform(cfg, newClient(cfg.BaseURL, "Bearer s", time.Second))
	p.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return p
}

// next returns the next event, or "" when the platform would keep polling.
func next(t *testing.T, p *Platform, polls int) (agentkit.MessageEvent, string) {
	t.Helper()
	for i := 0; i < polls; i++ {
		if len(p.queue) > 0 {
			break
		}
		if err := p.step(context.Background()); err != nil {
			p.fail(err)
		}
	}
	if len(p.queue) == 0 {
		return agentkit.MessageEvent{}, ""
	}
	ev, err := p.Receive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return ev, ev.Message.Content[0].Text
}

func TestWakesOncePerTaskAndIgnoresOwnCommits(t *testing.T) {
	f := newFake()
	f.goal, f.criteria = "首要目标", "验收条件"
	f.commit("A", "alice", "comment", "please do A")
	f.set(func() {
		f.inbox = []pending{{TaskID: "A", Title: "A", NextActor: "assignee", ForMe: true}, {TaskID: "B", NextActor: "assignee"}}
	})
	p := newTestPlatform(t, f)

	_, text := next(t, p, 1)
	if !strings.Contains(text, "任务 A") || !strings.Contains(text, "please do A") || !strings.Contains(text, "目标：首要目标") || !strings.Contains(text, "验收标准：验收条件") {
		t.Fatalf("first wake should include latest message: %q", text)
	}
	if _, text := next(t, p, 1); text != "" {
		t.Fatalf("blocked task must not wake: %q", text)
	}

	f.commit("A", "bot", "comment", "working on it")
	if _, text := next(t, p, 3); text != "" {
		t.Fatalf("own commit woke the agent: %q", text)
	}

	f.commit("A", "alice", "comment", "also cover B")
	_, text = next(t, p, 3)
	if !strings.Contains(text, "alice") || !strings.Contains(text, "also cover B") || strings.Contains(text, "working on it") || strings.Contains(text, "首要目标") || strings.Contains(text, "验收条件") {
		t.Fatalf("wake should carry only others' new commits: %q", text)
	}
}

func TestCommitsWhileNotWaitingAreReportedWhenItReturns(t *testing.T) {
	f := newFake()
	f.set(func() { f.inbox = []pending{{TaskID: "A", NextActor: "assignee", ForMe: true}} })
	p := newTestPlatform(t, f)
	next(t, p, 1)

	// The agent asks the owner: the task leaves its inbox until the answer.
	f.set(func() { f.inbox = nil })
	f.commit("A", "bot", "question", "which format?")
	f.commit("A", "alice", "comment", "thinking")
	if _, text := next(t, p, 2); text != "" {
		t.Fatalf("woke while waiting on the owner: %q", text)
	}
	f.set(func() { f.inbox = []pending{{TaskID: "A", NextActor: "assignee", ForMe: true}} })
	f.commit("A", "alice", "answer", "markdown")
	_, text := next(t, p, 2)
	if strings.Contains(text, "thinking") || !strings.Contains(text, "markdown") || strings.Contains(text, "which format") {
		t.Fatalf("answer wake: %q", text)
	}
}

func TestEachTaskHasItsOwnSession(t *testing.T) {
	f := newFake()
	f.set(func() {
		f.inbox = []pending{{TaskID: "A", NextActor: "assignee", ForMe: true}, {TaskID: "B", NextActor: "addressee", ForMe: true}}
	})
	p := newTestPlatform(t, f)
	a, ta := next(t, p, 1)
	b, _ := next(t, p, 1)
	if !strings.Contains(ta, "任务 A") { // map order decides which wakes first
		a, b = b, a
	}
	ca := rctx.ResolveEnvelope(a, rctx.RoutePolicy{}).Conversation
	cb := rctx.ResolveEnvelope(b, rctx.RoutePolicy{}).Conversation
	if ca == "" || ca == cb {
		t.Fatalf("tasks share a session: %q %q", ca, cb)
	}
}

// A cancelled or lost task leaves the inbox: nothing is sent to its session,
// whether or not a turn is running; Taskloom fences the writes.
func TestLeavingTheInboxSendsNothing(t *testing.T) {
	f := newFake()
	f.set(func() { f.inbox = []pending{{TaskID: "A", NextActor: "assignee", ForMe: true}} })
	p := newTestPlatform(t, f)
	next(t, p, 1)
	f.set(func() { f.inbox, f.gone["A"] = nil, true })
	f.commit("A", "alice", "cancel", "")
	if _, text := next(t, p, 2); text != "" {
		t.Fatalf("session got %q", text)
	}
}

func TestOutageBacksOffAndKeepsCursor(t *testing.T) {
	f := newFake()
	f.set(func() { f.inbox = []pending{{TaskID: "A", NextActor: "assignee", ForMe: true}} })
	p := newTestPlatform(t, f)
	next(t, p, 1)

	f.set(func() { f.down = true })
	f.commit("A", "alice", "comment", "during outage")
	for i := 0; i < 5; i++ {
		if err := p.step(context.Background()); err == nil {
			t.Fatal("expected failure while down")
		} else {
			p.fail(err)
		}
	}
	if p.backoff <= p.poll || p.backoff > p.maxGap {
		t.Fatalf("backoff %v", p.backoff)
	}
	f.set(func() { f.down = false })
	_, text := next(t, p, 1)
	if !strings.Contains(text, "during outage") {
		t.Fatalf("change during outage lost: %q", text)
	}
}

func TestRejectedCursorResynchronizes(t *testing.T) {
	f := newFake()
	f.set(func() { f.inbox = []pending{{TaskID: "A", NextActor: "assignee", ForMe: true}} })
	p := newTestPlatform(t, f)
	next(t, p, 1)
	p.cursor = "not-a-number"
	if err := p.step(context.Background()); err != nil || p.started {
		t.Fatalf("bad cursor: err=%v started=%v", err, p.started)
	}
	if err := p.step(context.Background()); err != nil || !p.started || p.cursor == "not-a-number" {
		t.Fatalf("resync: err=%v started=%v cursor=%q", err, p.started, p.cursor)
	}
}

func TestRejectsHumanCredential(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(viewer{Subject: "alice", Kind: "human"})
	}))
	defer srv.Close()
	_ = f
	cfg := Config{BaseURL: srv.URL}
	cfg.SetDefaults()
	p := newPlatform(cfg, newClient(srv.URL, "Bearer s", time.Second))
	if err := p.step(context.Background()); err == nil || !strings.Contains(err.Error(), "human") {
		t.Fatalf("human credential accepted: %v", err)
	}
}

func TestReceiveStopsWithContext(t *testing.T) {
	f := newFake()
	cfg := Config{BaseURL: "http://127.0.0.1:1"}
	cfg.SetDefaults()
	p := newPlatform(cfg, newClient(cfg.BaseURL, "Bearer s", 100*time.Millisecond))
	_ = f
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := p.Receive(ctx); err == nil {
		t.Fatal("Receive returned without an event or error")
	}
}

// A parent blocked on its required subtasks leaves the inbox; when the last
// one completes it waits on the Agent again with no new commit of its own,
// and that re-entry wakes the Agent to deliver.
func TestReturningToTheInboxWakesWithoutNewCommits(t *testing.T) {
	f := newFake()
	f.set(func() { f.inbox = []pending{{TaskID: "P", NextActor: "assignee", ForMe: true}} })
	p := newTestPlatform(t, f)
	next(t, p, 1)
	f.set(func() { f.inbox = []pending{{TaskID: "P", NextActor: "assignee"}} })
	f.commit("P", "bot", "plan.changed", "split")
	if _, text := next(t, p, 2); text != "" {
		t.Fatalf("woke while blocked: %q", text)
	}
	f.set(func() {
		f.inbox = []pending{{TaskID: "P", NextActor: "assignee", ForMe: true}}
		f.events = append(f.events, change{TaskID: "P", Kind: "task.changed"})
	})
	if _, text := next(t, p, 2); !strings.Contains(text, "任务 P") {
		t.Fatalf("return to the inbox did not wake: %q", text)
	}
	f.set(func() { f.events = append(f.events, change{TaskID: "P", Kind: "task.changed"}) })
	if _, text := next(t, p, 2); text != "" {
		t.Fatalf("woke again while still waiting: %q", text)
	}
}

// A stale cursor (older than the retained events) answers 409; the adapter
// resynchronizes from the task list instead of retrying forever.
func TestExpiredCursorResynchronizes(t *testing.T) {
	f := newFake()
	f.set(func() { f.inbox = []pending{{TaskID: "A", NextActor: "assignee", ForMe: true}} })
	p := newTestPlatform(t, f)
	next(t, p, 1)
	f.commit("A", "alice", "comment", "one")
	f.set(func() { f.floor = len(f.events) + 1 })
	if err := p.step(context.Background()); err != nil || p.started {
		t.Fatalf("expired cursor: err=%v started=%v", err, p.started)
	}
	f.set(func() { f.floor = 0 })
	if err := p.step(context.Background()); err != nil || !p.started {
		t.Fatalf("resync: err=%v started=%v", err, p.started)
	}
}

func TestLongTimelineLatestOnly(t *testing.T) {
	f := newFake()
	for i := 0; i < 250; i++ {
		f.commit("A", "alice", "comment", "old "+strconv.Itoa(i))
	}
	f.set(func() { f.inbox = []pending{{TaskID: "A", NextActor: "assignee", ForMe: true}} })
	p := newTestPlatform(t, f)
	f.set(func() { f.reads = nil })
	if _, text := next(t, p, 1); !strings.Contains(text, "任务 A") {
		t.Fatalf("first wake: %q", text)
	}
	if len(f.reads) != 1 || strings.Contains(f.reads[0], "before=") {
		t.Fatalf("first wake should read only the newest page: %v", f.reads)
	}
	for i := 0; i < 150; i++ {
		f.commit("A", "alice", "comment", "new "+strconv.Itoa(i))
	}
	f.set(func() { f.reads = nil })
	_, text := next(t, p, 1)
	if strings.Count(text, "new ") != 1 || !strings.Contains(text, "new 149") || strings.Contains(text, "old ") || strings.Contains(text, "read_task") {
		t.Fatal(text)
	}
	if len(f.reads) != 1 || strings.Contains(f.reads[0], "before=") {
		t.Fatal(f.reads)
	}
}

func TestSessionMCPUsesInboundIdentity(t *testing.T) {
	for _, id := range []string{"", "work"} {
		p := newTestPlatform(t, newFake())
		p.SetPlatformInstance(id)
		old := p.event("task", "wake").Envelope.Route
		if _, err := p.SessionMCPServers(rctx.WithRoute(t.Context(), old)); err == nil {
			t.Fatal("unverified account")
		}
		if err := p.start(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := p.SessionMCPServers(rctx.WithRoute(t.Context(), old)); err == nil {
			t.Fatal("unscoped session")
		}
		route := p.event("task", "wake").Envelope.Route
		specs, err := p.SessionMCPServers(rctx.WithRoute(context.Background(), route))
		if err != nil || len(specs) != 1 || specs[0].HTTP == nil {
			t.Fatalf("missing server: %v", err)
		}
		h := specs[0].HTTP
		if h.URL != p.api.base+"/mcp" || h.Headers["Authorization"] != p.api.authorization {
			t.Fatal("MCP identity differs from change feed")
		}
		route.Instance = "other"
		if _, err := p.SessionMCPServers(rctx.WithRoute(context.Background(), route)); err == nil {
			t.Fatal("accepted another instance")
		}
	}
}

func TestAccountScopedSessions(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/me" {
			tenant, subject, _ := strings.Cut(r.Header.Get("Authorization"), "/")
			json.NewEncoder(w).Encode(viewer{Tenant: tenant, Subject: subject, Kind: "agent", Prompt: tenant + " " + subject, PromptVersion: 1})
			return
		}
		r.Header.Set("Authorization", f.auth)
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	cfg := Config{BaseURL: srv.URL + "/v1"}
	cfg.SetDefaults()
	makePlatform := func(instance, auth string) *Platform {
		p := newPlatform(cfg, newClient(cfg.BaseURL, auth, time.Second))
		p.SetPlatformInstance(instance)
		if err := p.start(t.Context()); err != nil {
			t.Fatal(err)
		}
		return p
	}
	first := makePlatform("one", "tenant/architect")
	ev := first.event("same-task", "wake")
	base := rctx.ResolveEnvelope(ev, rctx.RoutePolicy{})
	if target, ok := rctx.DecodeSessionRoute(base.Route); !ok || target.ChannelID != "same-task" {
		t.Fatal("host cannot look up raw task ID")
	}
	checkRole := func(p *Platform, env agentkit.TurnEnvelope) {
		t.Helper()
		p.routeChange(change{TaskID: "same-task", Action: "ready", Sequence: 1})
		msg, text := next(t, p, 0)
		got := strings.ReplaceAll(p.api.authorization, "/", " ")
		if !strings.HasPrefix(text, "[Taskloom]") || strings.Contains(text, got) || rctx.ResolveEnvelope(msg, rctx.RoutePolicy{}).Conversation != env.Conversation {
			t.Fatal("wrong role or route", text)
		}
		p.routeChange(change{TaskID: "same-task", Action: "ready", Sequence: 2})
		if _, text := next(t, p, 0); text == "" || strings.Contains(text, got) {
			t.Fatal("duplicate role", text)
		}

	}
	checkRole(first, base)
	for _, p := range []*Platform{makePlatform("two", "tenant/dev"), makePlatform("one", "tenant/dev"), makePlatform("one", "other/architect")} {
		other := rctx.ResolveEnvelope(p.event("same-task", "wake"), rctx.RoutePolicy{})
		checkRole(p, other)
		if base.Conversation == other.Conversation || base.Workspace == other.Workspace || rctx.ActiveEntryKey(base.Route, rctx.RoutePolicy{}, "") == rctx.ActiveEntryKey(other.Route, rctx.RoutePolicy{}, "") {
			t.Fatal("shared session scope")
		}
		if _, err := p.SessionMCPServers(rctx.WithRoute(t.Context(), base.Route)); err == nil {
			t.Fatal("accepted another identity's route")
		}
	}
	restarted := makePlatform("one", "tenant/architect")
	if rctx.ResolveEnvelope(restarted.event("same-task", "wake"), rctx.RoutePolicy{}).Conversation != base.Conversation {
		t.Fatal("restart lost stable session")
	}
}

func TestProfileMetadataOnDispatchAndRecovery(t *testing.T) {
	f := newFake()
	f.role = "old"
	p := newTestPlatform(t, f)
	p.cfg.ProfileMetadataKey = "profile"
	p.cfg.StateDir = t.TempDir()
	if err := p.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.routeChange(change{TaskID: "A", Action: "ready", Sequence: 1})
	p.routeChange(change{TaskID: "A", Action: "ready", Sequence: 2})
	p.profileUntil = time.Time{}
	f.set(func() { f.role = "architect"; f.down = true })
	p.sleep = func(context.Context, time.Duration) error { return context.Canceled }
	if _, err := p.Receive(t.Context()); err != context.Canceled || len(p.queue) != 1 {
		t.Fatal("failed read consumed wake", err)
	}
	f.set(func() { f.down = false })
	if ev, text := next(t, p, 0); strings.Contains(text, "architect") || ev.Envelope.Metadata["profile"].(map[string]any)["prompt"] != "architect" {
		t.Fatal(text)
	}
	p.routeChange(change{TaskID: "A", Action: "stop", Sequence: 3})
	if _, text := next(t, p, 0); text != "/stop" {
		t.Fatal(text)
	}
	p.routeChange(change{TaskID: "B", Action: "ready", Sequence: 4})
	if err := p.persist(); err != nil {
		t.Fatal(err)
	}
	f.set(func() { forMe("B")(f); f.role = "tester"; f.goal = "恢复目标" })
	q := newPlatform(p.cfg, p.api)
	if err := q.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ev, text := next(t, q, 0); !strings.Contains(text, "恢复目标") || strings.Contains(text, "tester") || strings.Contains(text, "architect") || ev.Envelope.Metadata["profile"].(map[string]any)["prompt"] != "tester" {
		t.Fatal(text)
	}
	if strings.Contains(q.lastWrite, "恢复目标") || strings.Contains(q.lastWrite, "tester") || strings.Contains(q.lastWrite, "architect") {
		t.Fatal("role persisted to journal")
	}
}

func TestVisibleProjectEventsDoNotCreateWork(t *testing.T) {
	p := &Platform{tasks: map[string]*taskState{}}
	for _, a := range []string{"", "update", "stop", "future"} {
		p.routeChange(change{TaskID: "sibling", Action: a, Sequence: 12})
	}
	if len(p.tasks) != 0 || len(p.queue) != 0 {
		t.Fatal("unrelated change created work")
	}
}

func TestTaskDeltaWithoutRoleInjection(t *testing.T) {
	f := newFake()
	f.role = "architect"
	p := newTestPlatform(t, f)

	if err := p.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.commit("A", "rock", "comment", "first direction")
	f.commit("A", "rock", "comment", "second direction")
	p.routeChange(change{TaskID: "A", Sequence: 1, Action: "ready", Reason: "commit.append"})
	p.routeChange(change{TaskID: "A", Sequence: 2, Action: "ready", Reason: "commit.append"})
	_, msg := next(t, p, 0)
	if strings.Contains(msg, "architect") || strings.Count(msg, "direction") != 1 || !strings.Contains(msg, "second direction") {
		t.Fatal(msg)
	}
	f.commit("B", "rock", "comment", "unrelated")
	f.commit("A", "other-agent", "comment", "third")
	latest := strconv.FormatInt(f.commits["A"][2].Sequence, 10)
	p.routeChange(change{TaskID: "A", Sequence: 3, Action: "ready", Reason: "commit.append"})
	_, msg = next(t, p, 0)
	for _, want := range []string{"事件序号 3", "最新动态（全局序号） #" + latest + " · other-agent"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("missing %q: %s", want, msg)
		}
	}
	if strings.Contains(msg, "unrelated") || strings.Contains(msg, "direction") || !strings.Contains(msg, "third") {
		t.Fatal(msg)
	}
}

func TestTaskLocalNumbersAcrossHandoff(t *testing.T) {
	f := newFake()
	p := newTestPlatform(t, f)
	if err := p.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.add("A", commitView{TaskSequence: 41, Author: "forge", Kind: "comment", Body: "handoff"})
	f.commit("B", "rock", "comment", "other")
	f.add("A", commitView{TaskSequence: 42, Author: "rock", Kind: "comment", Body: "follow up"})
	p.routeChange(change{TaskID: "A", Sequence: 900, Action: "ready", Reason: "commit.append"})
	_, msg := next(t, p, 0)
	if strings.Contains(msg, "handoff") || strings.Contains(msg, "read_task") || strings.Contains(msg, "补读") {
		t.Fatal(msg)
	}
	for _, want := range []string{"事件序号 900", "最新动态 #42 · rock", "follow up"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("missing %q: %s", want, msg)
		}
	}
}

func TestAuthenticatedProfileMetadata(t *testing.T) {
	f := newFake()
	f.role = "initial"
	p := newTestPlatform(t, f)

	p.cfg.ProfileMetadataKey = "local.profile"
	now := time.Now()
	p.now = func() time.Time { return now }
	if err := p.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.set(func() { f.role = "updated" })
	for i, want := range []string{"initial", "updated"} {
		p.routeChange(change{TaskID: []string{"A", "B"}[i], Action: "ready", Sequence: int64(i + 1)})
		ev, text := next(t, p, 0)
		profile, ok := ev.Envelope.Metadata["local.profile"].(map[string]any)
		if !ok || profile["prompt"] != want || profile["tenant"] != "t" || profile["subject"] != "bot" || strings.Contains(text, want) {
			t.Fatal("bad profile delivery", i)
		}
		now = now.Add(time.Minute)
	}
}

func TestFirstReadySummary(t *testing.T) {
	f := newFake()
	f.goal, f.criteria = strings.Repeat("测", 1201), " 检查结果 "
	p := newTestPlatform(t, f)
	if err := p.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"A", "A", "B"} {
		f.commit(id, "rock", "comment", "最新留言")
		p.routeChange(change{TaskID: id, Sequence: int64(i + 1), Action: "ready", Reason: "commit.append"})
		_, msg := next(t, p, 0)
		if len(f.reads) != i+1 || strings.Count(msg, "最新留言") != 1 {
			t.Fatal(f.reads, msg)
		}
		for _, part := range []string{"目标：" + strings.Repeat("测", 1200) + "…", "验收标准：检查结果", "read_task"} {
			if strings.Contains(msg, part) != (i != 1) {
				t.Fatal(msg)
			}
		}
	}
}
