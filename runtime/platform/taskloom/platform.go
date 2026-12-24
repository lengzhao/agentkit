// Package taskloom is the platform/taskloom plugin: it connects an AgentKit
// runner to a Taskloom task system (github.com/lengzhao/taskloom) as one of
// its Agents. It follows the Agent's authorized change feed and wakes one AgentKit
// session per task when that task is waiting on the Agent. All reads use the
// shared business API with the Agent's own credential; all writes stay with
// the Agent's MCP tools, so business rules, fencing and authorization remain
// in Taskloom.
//
// New servers supply per-viewer actions. The legacy inbox path is retained
// for bootstrap, cursor expiry and servers without action hints. Normal turn
// completion never schedules a continuation loop.
package taskloom

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lengzhao/agentkit"
	capacp "github.com/lengzhao/agentkit/cap/acp"
	"github.com/lengzhao/agentkit/cap/ingress"
	rtingress "github.com/lengzhao/agentkit/runtime/ingress"
	"github.com/lengzhao/agentkit/runtime/platform/common"
	"github.com/lengzhao/agentkit/runtime/rctx"
)

const platformID = "taskloom"

// Config wires the platform to one Taskloom deployment and one Agent credential.
type Config struct {
	// AgentID optionally selects a strict AgentKit target for task wakes. Empty retains legacy bindings and steering.
	AgentID agentkit.AgentID `json:"agentId,omitempty"`
	// BaseURL is the Taskloom API root, e.g. http://taskloom:8899/v1.
	BaseURL string `json:"baseUrl"`
	// AuthorizationEnv names the environment variable holding the full
	// Authorization header value ("Bearer <secret>"); the secret never sits in
	// config. Default TASKLOOM_AUTHORIZATION.
	AuthorizationEnv string `json:"authorizationEnv"`
	// PollSeconds controls recovery checks and HTTP fallback polling.
	// WebSocket changes are processed immediately.
	PollSeconds int `json:"pollSeconds"`
	// RequestTimeoutSeconds bounds each HTTP request. Default 15.
	RequestTimeoutSeconds int `json:"requestTimeoutSeconds"`
	// MaxBackoffSeconds caps HTTP backoff and sets the WebSocket retry interval.
	MaxBackoffSeconds int `json:"maxBackoffSeconds"`
	// StateDir stores the account-scoped cursor and recovery journal.
	StateDir string `json:"stateDir,omitempty"`
	// Deprecated: old continuation options remain parseable during upgrades.
	// A negative ContinueAfterSeconds disables recovery for old opt-out configs.
	ContinueAfterSeconds int `json:"continueAfterSeconds"`
	ContinueMaxIdle      int `json:"continueMaxIdle"`
	ContinueMaxRounds    int `json:"continueMaxRounds"`
}

func (c *Config) SetDefaults() {
	if strings.TrimSpace(c.AuthorizationEnv) == "" {
		c.AuthorizationEnv = "TASKLOOM_AUTHORIZATION"
	}
	if c.PollSeconds == 0 {
		c.PollSeconds = 3
	}
	if c.RequestTimeoutSeconds == 0 {
		c.RequestTimeoutSeconds = 15
	}
	if c.MaxBackoffSeconds == 0 {
		c.MaxBackoffSeconds = 60
	}
	if c.ContinueAfterSeconds == 0 {
		c.ContinueAfterSeconds = 120
	}
	if c.ContinueMaxIdle == 0 {
		c.ContinueMaxIdle = 3
	}
	if c.ContinueMaxRounds == 0 {
		c.ContinueMaxRounds = 20
	}
}

func (c *Config) Validate() error {
	if !strings.HasPrefix(c.BaseURL, "http://") && !strings.HasPrefix(c.BaseURL, "https://") {
		return fmt.Errorf("platform/taskloom baseUrl must be an http(s) URL, got %q", c.BaseURL)
	}
	if c.PollSeconds < 1 || c.RequestTimeoutSeconds < 1 || c.MaxBackoffSeconds < c.PollSeconds {
		return fmt.Errorf("platform/taskloom needs pollSeconds >= 1, requestTimeoutSeconds >= 1 and maxBackoffSeconds >= pollSeconds")
	}
	if c.ContinueAfterSeconds < 1 && c.ContinueAfterSeconds != -1 || c.ContinueMaxIdle < 1 || c.ContinueMaxRounds < 1 {
		return fmt.Errorf("platform/taskloom needs continueAfterSeconds >= 1 (or -1 to turn continuation off), continueMaxIdle >= 1 and continueMaxRounds >= 1")
	}
	return nil
}

// taskState is what the adapter remembers about one task in this process.
// StateDir enables durable event tracking independently of the session log.
type taskState struct {
	roleSent bool  // first non-control dispatch per task in this platform process
	seen     int64 // last timeline sequence already reported to the Agent
	woken    bool  // woken at least once since this process started
	// waiting is whether the task waited on the Agent at the last review that
	// covered it. A task that stops waiting and later waits again re-enters the
	// inbox and is woken, even when nobody else wrote to it.
	waiting bool
	work    workState
}

type Platform struct {
	common.InstanceIdentity
	scope  atomic.Pointer[string]
	cfg    Config
	api    *client
	poll   time.Duration
	maxGap time.Duration
	sleep  func(context.Context, time.Duration) error

	// State touched only by the runner's Receive loop.
	me          string
	cursor      string
	started     bool
	queue       []queued
	backoff     time.Duration
	retryStream time.Time
	journal     string
	tasks       map[string]*taskState
	now         func() time.Time

	// Turn ends reported by Send, which runs on the runner's goroutines;
	// Receive takes them under endMu and handles them on its own loop.
	endMu     sync.Mutex
	lastWrite string
	ended     []turnEnd
}

// queued is one wake waiting to be returned by Receive.
type queued struct {
	control bool
	task    string
	ev      agentkit.MessageEvent
}

// New registers platform/taskloom.
func New(cfg Config) (agentkit.Platform, error) {
	cfg.SetDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	auth := strings.TrimSpace(os.Getenv(cfg.AuthorizationEnv))
	if auth == "" {
		return nil, fmt.Errorf("platform/taskloom: environment variable %s is empty", cfg.AuthorizationEnv)
	}
	return platformWithAuth(cfg, auth), nil
}

// NewWithAuthorization accepts a host-managed header without changing process environment.
func NewWithAuthorization(cfg Config, authorization string) (agentkit.Platform, error) {
	cfg.SetDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(authorization) == "" {
		return nil, errors.New("platform/taskloom: empty authorization")
	}
	return platformWithAuth(cfg, authorization), nil
}

// NewWithAuthorizationSource keeps the same feed and journal across credential
// rotation. The host verifies each lease for the same tenant and Agent before
// publishing it. The source must be safe for concurrent HTTP, WS and MCP reads.
func NewWithAuthorizationSource(cfg Config, current func() (string, error)) (agentkit.Platform, error) {
	cfg.SetDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if current == nil {
		return nil, errors.New("platform/taskloom: missing authorization source")
	}
	p := platformWithAuth(cfg, "")
	p.api.currentAuth = current
	return p, nil
}

func platformWithAuth(cfg Config, auth string) *Platform {
	return newPlatform(cfg, newClient(cfg.BaseURL, auth, time.Duration(cfg.RequestTimeoutSeconds)*time.Second))
}

func newPlatform(cfg Config, api *client) *Platform {
	return &Platform{
		cfg:    cfg,
		api:    api,
		poll:   time.Duration(cfg.PollSeconds) * time.Second,
		maxGap: time.Duration(cfg.MaxBackoffSeconds) * time.Second,
		sleep:  sleepContext,
		tasks:  map[string]*taskState{},
		now:    time.Now,
	}
}

func (p *Platform) PlatformID() string { return platformID }

// Receive owns the socket while waiting. Returning an event releases it;
// the next Receive resumes from the last successfully reviewed cursor.
func (p *Platform) Receive(ctx context.Context) (agentkit.MessageEvent, error) {
	for {
		if err := ctx.Err(); err != nil {
			return agentkit.MessageEvent{}, err
		}
		if len(p.queue) > 0 {
			q := p.queue[0]
			st := p.state(q.task)
			// Resolve after queue coalescing, including recovered and retry wakes.
			// Do not change the queued event if reading or checkpointing fails.
			first := !q.control && !st.roleSent
			if first {
				role, err := p.readRole(ctx, q.ev.Envelope.Route)
				if err != nil {
					p.fail(err)
					if err := p.sleep(ctx, p.backoff); err != nil {
						return agentkit.MessageEvent{}, err
					}
					if err := p.step(ctx); err != nil {
						p.fail(err)
					}
					continue
				}
				p.backoff = 0
				if role != "" {
					q.ev.Message.Content = []agentkit.ContentPart{{Type: "text", Text: "[Taskloom Agent 角色说明]\n" + role + "\n\n" + q.ev.Message.Content[0].Text}}
				}
			}
			if !q.control {
				q.ev.Message.Content[0].Text += "\n如使用子代理，请在本轮等待并核验结果再结束，避免子代理随会话退出而中断。"
				st.work.Status = "running"
				st.work.Updated = p.now()
			}
			if err := p.persist(); err != nil {
				return agentkit.MessageEvent{}, err
			}
			if first {
				st.roleSent = true
			}
			p.queue = p.queue[1:]
			return q.ev, nil
		}
		if p.started && p.backoff == 0 && !time.Now().Before(p.retryStream) {
			err := p.listen(ctx)
			if err == nil {
				continue
			}
			if ctx.Err() != nil {
				return agentkit.MessageEvent{}, ctx.Err()
			}
			// An old server or a lost connection: catch up immediately over HTTP.
			p.retryStream = time.Now().Add(p.maxGap)
			slog.Debug("taskloom stream unavailable, using HTTP change feed")
			if err = p.step(ctx); err != nil {
				p.fail(err)
			}
			continue
		}
		wait := p.poll
		if p.backoff > 0 {
			wait = p.backoff
		}
		if p.started {
			if err := p.sleep(ctx, wait); err != nil {
				return agentkit.MessageEvent{}, err
			}
		}
		if err := p.step(ctx); err != nil {
			if ctx.Err() != nil {
				return agentkit.MessageEvent{}, ctx.Err()
			}
			p.fail(err)
			if !p.started {
				if err := p.sleep(ctx, p.backoff); err != nil {
					return agentkit.MessageEvent{}, err
				}
			}
			continue
		}
		p.backoff = 0
	}
}

func (p *Platform) fail(err error) {
	if p.backoff == 0 {
		p.backoff = p.poll
	} else {
		p.backoff = min(2*p.backoff, p.maxGap)
	}
	level := slog.LevelWarn
	if errors.Is(err, errAuth) {
		// A rejected credential needs an operator; keep running so a restored
		// credential store or a restart with a new secret recovers.
		level = slog.LevelError
		p.backoff = p.maxGap
	}
	slog.Log(context.Background(), level, "taskloom poll failed", "err", err, "retry_in", p.backoff.String())
}

func (p *Platform) step(ctx context.Context) error {
	if !p.started {
		return p.start(ctx)
	}
	page, err := p.api.changes(ctx, p.cursor)
	if err != nil {
		if errors.Is(err, errBadCursor) {
			// The cursor does not belong to this database any more (restored
			// or replaced). Resynchronize from the inbox instead of guessing.
			slog.Warn("taskloom cursor rejected, resynchronizing", "err", err)
			p.started = false
			return nil
		}
		return err
	}
	return p.applyPage(ctx, page)
}

func (p *Platform) applyPage(ctx context.Context, page changePage) error {
	if len(page.Changes) == 0 {
		return p.checkpoint(ctx, page.Cursor)
	}
	// Sequence zero denotes the legacy feed. New feeds never infer
	// business readiness by diffing comments.
	if page.Changes[0].Sequence > 0 {
		// The server omits task events once read access is revoked.
		// Recheck visibility before releasing any wakes from this page.
		var accessSeq int64
		for _, ev := range page.Changes {
			if ev.Kind == "access.changed" {
				accessSeq = ev.Sequence
			}
		}
		if accessSeq > 0 {
			for id, st := range p.tasks {
				switch st.work.Status {
				case "queued", "running", "retry", "checking":
				default:
					continue
				}
				if _, err := p.api.task(ctx, id); errors.Is(err, errGone) {
					p.routeChange(change{Sequence: accessSeq, TaskID: id, Action: "stop"})
				} else if err != nil {
					return err
				}
			}
		}
		for _, ev := range page.Changes {
			p.routeChange(ev)
		}
		return p.checkpoint(ctx, page.Cursor)
	}
	ids := map[string]bool{}
	all := false
	for _, c := range page.Changes {
		if c.Kind == "access.changed" {
			all = true
		}
		if c.TaskID != "" {
			ids[c.TaskID] = true
		}
	}
	if err := p.review(ctx, ids, all); err != nil {
		return err // keep the cursor: the same changes are read again
	}
	return p.checkpoint(ctx, page.Cursor)
}

// start takes the cursor before reading the inbox, so no change falls between
// the two reads; a change seen twice only re-evaluates a task.
func (p *Platform) start(ctx context.Context) error {
	v, err := p.api.me(ctx)
	if err != nil {
		return err
	}
	if v.Kind != "" && v.Kind != "agent" {
		return fmt.Errorf("%w: credential belongs to a %s, not an agent", errAuth, v.Kind)
	}
	page, err := p.api.changes(ctx, "")
	if err != nil {
		return err
	}
	if v.Tenant == "" || v.Subject == "" {
		return fmt.Errorf("%w: missing taskloom identity", errAuth)
	}
	scope := p.accountScope(v)
	if !p.scope.CompareAndSwap(nil, &scope) && *p.scope.Load() != scope {
		return fmt.Errorf("%w: taskloom identity changed", errAuth)
	}
	p.me = v.Subject
	if p.journal == "" && p.cfg.StateDir != "" {
		loaded, err := p.restore(ctx, v)
		if err != nil {
			return err
		}
		if loaded {
			p.started = true
			return nil
		}
	}
	if err := p.review(ctx, nil, true); err != nil {
		return err
	}
	if err := p.checkpoint(ctx, page.Cursor); err != nil {
		return err
	}
	p.started = true
	slog.Info("taskloom platform started", "agent", p.me, "tenant", v.Tenant)
	return nil
}

// review wakes the given tasks (every inbox task when all is set) that wait on
// the Agent. The inbox is derived by Taskloom from the same facts as every
// snapshot, so the adapter keeps no copy of business rules.
func (p *Platform) review(ctx context.Context, ids map[string]bool, all bool) error {
	inbox, err := p.api.inbox(ctx)
	if err != nil {
		return err
	}
	// Rows not waiting on the Agent (e.g. blocked on subtasks) have nothing to do yet.
	waiting := map[string]bool{}
	for _, it := range inbox {
		if it.ForMe {
			waiting[it.TaskID] = true
		}
	}
	for id, st := range p.tasks {
		if (all || ids[id]) && !waiting[id] {
			st.waiting = false
		}
	}
	for _, it := range inbox {
		if !it.ForMe || !all && !ids[it.TaskID] {
			continue
		}
		if err := p.wakeIfNew(ctx, it); err != nil {
			return err
		}
	}
	return nil
}

func (p *Platform) state(id string) *taskState {
	st := p.tasks[id]
	if st == nil {
		st = &taskState{}
		p.tasks[id] = st
	}
	return st
}

// wakeIfNew wakes the task's session when it enters the inbox, and while it
// stays there only when someone other than the Agent wrote to it.
func (p *Platform) wakeIfNew(ctx context.Context, it pending) error {
	st := p.state(it.TaskID)
	switch st.work.Status {
	case "interrupted", "stopping", "failed", "retry":
		return nil
	}
	// Before the first wake the history is not reported, only its position.
	title, commits, err := p.api.commitsAfter(ctx, it.TaskID, st.seen, !st.woken)
	if errors.Is(err, errGone) {
		return nil // lost between the inbox read and this one; the next change says more
	}
	if err != nil {
		return err
	}
	var others []commitView
	for _, c := range commits {
		st.seen = max(st.seen, c.Sequence)
		if c.Author != p.me {
			others = append(others, c)
		}
	}
	first, entered := !st.woken, !st.waiting
	st.waiting = true
	if !entered && len(others) == 0 {
		return nil
	}
	st.woken = true
	if st.work.Status != "running" {
		st.work.Status = "queued"
		st.work.Reminded = false
		st.work.Continuations = 0
	}
	st.work.Waiting = false
	st.work.Updated = p.now()
	slog.Info("taskloom wake", "task", it.TaskID, "next_actor", it.NextActor, "first", first, "entered", entered, "new_commits", len(others))
	p.queue = append(p.queue, queued{task: it.TaskID, ev: p.event(it.TaskID, wakeText(it, title, others, first))})
	return nil
}

// event addresses one task's session. Each task is its own channel, so its
// history and steering stay apart from every other task.
func (p *Platform) event(taskID, text string) agentkit.MessageEvent {
	ev := agentkit.MessageEvent{Message: agentkit.ModelMessage{
		Role:    "user",
		Content: []agentkit.ContentPart{{Type: "text", Text: text}},
	}}
	// Hosts such as AgentDock use ChannelID for task lookup. Scope only
	// the delivery key so the business identifier remains unchanged.
	ev = rctx.WithInboundRoute(ev, agentkit.SessionRouteInput{Platform: platformID, Instance: p.routeInstance(), ChannelID: taskID, DeliveryID: p.taskDelivery(taskID)})
	if target := agentkit.AgentID(strings.TrimSpace(string(p.cfg.AgentID))); target != "" {
		ev.Envelope.AgentID = target
		ev = rtingress.WithEventDelivery(ev, ingress.EventDelivery{Type: "task.ready", ExplicitAgent: true})
	}
	return ev
}

// Send posts nothing: the Agent reports to people through Taskloom tools. It
// records turn outcomes for bounded recovery and close-out checks.
func (p *Platform) Send(_ context.Context, out agentkit.OutboundEvent) error {
	switch out.Type {
	case agentkit.EventTurnEnd:
		slog.Info("taskloom turn end", "session", rctx.OutboundRouteID(out), "data", truncate(string(out.Data), 300))
		return p.turnEnded(out, false)
	case "error":
		slog.Warn("taskloom turn error", "session", rctx.OutboundRouteID(out), "data", truncate(string(out.Data), 500))
		return p.turnEnded(out, true)
	}
	return nil
}

func wakeText(it pending, title string, others []commitView, first bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Taskloom] 任务 %s「%s」现在等你处理（你的角色：%s）。\n", it.TaskID, title, it.NextActor)
	if !first && len(others) > 0 {
		b.WriteString("自你上次被唤醒后，其他人的新动态：\n")
		for _, c := range others {
			fmt.Fprintf(&b, "- %s（%s）：%s\n", c.Author, c.Kind, truncate(strings.TrimSpace(c.Body), 800))
		}
	}
	fmt.Fprintf(&b, "只处理这个任务：先 read_task(task_id=%q) 读取完整情况再按规则推进；完成用 submit_result，等待用 wait，需要回答用 ask。核对已有操作后再执行，避免重复副作用。", it.TaskID)
	return b.String()
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (p *Platform) routeInstance() string {
	if id := p.PlatformInstance(); id != "" {
		return id
	}
	return platformID
}

func (p *Platform) taskDelivery(taskID string) agentkit.SessionID {
	if scope := p.scope.Load(); scope != nil {
		return rctx.BuildDeliverySessionID(platformID, "tl-"+*scope+"-"+taskID, "", "")
	}
	return ""
}

func (p *Platform) checkRoute(route agentkit.RouteRef) error {
	target, ok := rctx.DecodeSessionRoute(route)
	if route.Platform != platformID || route.Instance != p.routeInstance() || !ok || target.ChannelID == "" || target.DeliveryID == "" || target.DeliveryID != p.taskDelivery(target.ChannelID) {
		return fmt.Errorf("taskloom: mismatched platform instance or identity")
	}
	return nil
}

// SessionMCPServers uses the same client identity as the change feed.
func (p *Platform) SessionMCPServers(ctx context.Context) ([]capacp.SessionMCPServer, error) {
	route := rctx.RouteRefFromContext(ctx)
	if route.Platform != platformID {
		return nil, nil
	}
	if err := p.checkRoute(route); err != nil {
		return nil, err
	}
	auth, err := p.api.authHeader()
	if err != nil {
		return nil, err
	}
	return []capacp.SessionMCPServer{{HTTP: &capacp.HTTPMCPServer{
		Name: platformID, URL: p.api.base + "/mcp", Type: "streamable-http",
		Headers: map[string]string{"Authorization": auth},
	}}}, nil
}

// readRole reads the current authenticated role without caching it across
// sessions. Never index roles by the task ID or the shared ACP engine.
func (p *Platform) readRole(ctx context.Context, route agentkit.RouteRef) (string, error) {
	if err := p.checkRoute(route); err != nil {
		return "", err
	}
	v, err := p.api.me(ctx)
	if err != nil {
		return "", err
	}
	if v.Kind != "agent" || p.accountScope(v) != *p.scope.Load() {
		return "", fmt.Errorf("%w: taskloom identity changed", errAuth)
	}
	return strings.TrimSpace(v.Prompt), nil
}
