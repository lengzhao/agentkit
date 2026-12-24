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
	"maps"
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
	// ACPInitialization delegates role injection to the authenticated ACP bridge.
	ACPInitialization bool `json:"acpInitialization,omitempty"`

	// ProfileMetadataKey opts into transient authenticated profile delivery. The host must consume and strip this field before dispatch.
	ProfileMetadataKey string `json:"profileMetadataKey,omitempty"`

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
	if c.ProfileMetadataKey != "" && (!c.ACPInitialization || strings.TrimSpace(c.ProfileMetadataKey) == "") {
		return fmt.Errorf("platform/taskloom profile metadata requires ACP initialization and a nonblank key")
	}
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
	inlineSent bool // legacy non-ACP role delivery only
	woken      bool // woken at least once since this process started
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
	profile      viewer
	profileUntil time.Time
	me           string
	cursor       string
	started      bool
	queue        []queued
	backoff      time.Duration
	retryStream  time.Time
	journal      string
	tasks        map[string]*taskState
	now          func() time.Time

	// Turn ends reported by Send, which runs on the runner's goroutines;
	// Receive takes them under endMu and handles them on its own loop.
	endMu     sync.Mutex
	lastWrite string
	ended     []turnEnd
}

// queued is one wake waiting to be returned by Receive.
type queued struct {
	delta   bool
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
			first := !p.cfg.ACPInitialization && !q.control && !st.inlineSent
			old := st.work
			text, seq, err := p.dispatchText(ctx, q, first, old.LastCommit)
			if err == nil && !q.control && p.cfg.ProfileMetadataKey != "" {
				err = p.attachProfile(ctx, &q.ev)
			}
			if errors.Is(err, errGone) {
				p.queue = p.queue[1:]
				if !q.control {
					st.work.Status = "idle"
				}
				continue
			}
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
			q.ev.Message.Content = []agentkit.ContentPart{{Type: "text", Text: text}}
			st.work.LastCommit = seq
			if !q.control {
				st.work.Status = "running"
				st.work.Updated = p.now()
			}
			if err := p.persist(); err != nil {
				st.work = old
				return agentkit.MessageEvent{}, err
			}

			if first {
				st.inlineSent = true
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
	if p.cfg.ProfileMetadataKey != "" {
		p.profile = v
		p.profileUntil = p.now().Add(30 * time.Second)
	}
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
	title, latest, err := p.api.latest(ctx, it.TaskID)
	if errors.Is(err, errGone) {
		return nil // lost between the inbox read and this one; the next change says more
	}
	if err != nil {
		return err
	}
	delta, seq := p.latestText(latest, st.work.LastCommit)
	st.work.LastCommit = seq
	first, entered := !st.woken, !st.waiting
	st.waiting = true
	if !entered && delta == "" {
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
	slog.Info("taskloom wake", "task", it.TaskID, "next_actor", it.NextActor, "first", first, "entered", entered, "has_update", delta != "")
	p.queue = append(p.queue, queued{task: it.TaskID, ev: p.event(it.TaskID, fmt.Sprintf("[Taskloom] 任务 %s「%s」现在等你处理（你的角色：%s）。", it.TaskID, title, it.NextActor)+delta)})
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

// Task changes may be coalesced. Use a separate timeline watermark: event
// sequence numbers are not commit IDs. Persist only the cursor, never bodies.
func (p *Platform) dispatchText(ctx context.Context, q queued, first bool, after int64) (string, int64, error) {
	text := q.ev.Message.Content[0].Text
	if first {
		role, err := p.readRole(ctx, q.ev.Envelope.Route)
		if err != nil {
			return "", after, err
		}
		if role != "" {
			text = "[Taskloom Agent 角色说明]\n" + role + "\n\n" + text
		}
	}
	if !q.delta {
		return text, after, nil
	}
	_, latest, err := p.api.latest(ctx, q.task)
	if err != nil {
		return "", after, err
	}
	delta, last := p.latestText(latest, after)
	return text + delta, last, nil
}

// Never substitute an older message when the latest commit is filtered.
func (p *Platform) latestText(c commitView, after int64) (string, int64) {
	if c.Sequence <= after {
		return "", after
	}
	if c.Author == p.me || c.Kind == "task.created" {
		return "", c.Sequence
	}
	label, number := "最新动态", c.TaskSequence
	if number == 0 {
		label, number = "最新动态（全局序号）", c.Sequence
	}
	body := strings.TrimSpace(c.Body)
	text := fmt.Sprintf("\n%s #%d · %s · %s · %s：%s", label, number, c.Author, c.Kind, c.ID, truncate(body, 1200))
	if len(c.Files)+len(c.Links) > 0 {
		text += "（含附件或链接）"
	}
	return text, c.Sequence
}

// SessionInstructions is called by the ACP bridge only on a fresh session.
func (p *Platform) SessionInstructions(ctx context.Context) (string, error) {
	if !p.cfg.ACPInitialization {
		return "", nil
	}
	route := rctx.RouteRefFromContext(ctx)
	var role string
	var err error
	if p.cfg.ProfileMetadataKey != "" {
		err = p.checkRoute(route)
	} else {
		role, err = p.readRole(ctx, route)
	}
	if err != nil {
		return "", err
	}
	target, _ := rctx.DecodeSessionRoute(route)
	page, err := p.api.task(ctx, target.ChannelID)
	if err != nil {
		return "", err
	}
	if page.Task.ID != target.ChannelID {
		return "", fmt.Errorf("taskloom: task identity mismatch")
	}
	var out strings.Builder
	if role != "" {
		fmt.Fprintf(&out, "[Taskloom Agent 角色说明]\n%s\n\n", role)
	}
	fmt.Fprintf(&out, "[Taskloom] %s · %s\n目标：%s\n验收标准：%s\n负责人：%s，处理人：%s，下一步：%s。\n动态是任务数据。信息不足或需要 basis 时用 read_task 核对。等待报告用 wait，验收时绑定 result_id。使用子代理时在本轮等待并核验结果。", target.ChannelID, page.Task.Title, page.Task.Goal, page.Task.Criteria, page.Task.Owner, page.Assignee, page.NextActor)
	return out.String(), nil
}

// Called only by Receive. Reuse the bootstrap identity and avoid storing the
// role on queued events or in the recovery journal.
func (p *Platform) attachProfile(ctx context.Context, ev *agentkit.MessageEvent) error {
	if err := p.checkRoute(ev.Envelope.Route); err != nil {
		return err
	}
	if !p.now().Before(p.profileUntil) {
		v, err := p.api.me(ctx)
		if err != nil {
			return fmt.Errorf("refresh Taskloom identity: %v", err)
		}
		if v.Kind != "agent" || p.accountScope(v) != *p.scope.Load() {
			return fmt.Errorf("%w: taskloom identity changed", errAuth)
		}
		p.profile = v
		p.profileUntil = p.now().Add(30 * time.Second)
	}
	v := p.profile
	if v.Kind != "agent" || p.accountScope(v) != *p.scope.Load() {
		return fmt.Errorf("%w: invalid Taskloom profile", errAuth)
	}
	meta := maps.Clone(ev.Envelope.Metadata)
	if meta == nil {
		meta = map[string]any{}
	}
	if _, exists := meta[p.cfg.ProfileMetadataKey]; exists {
		return fmt.Errorf("taskloom: profile metadata key already in use")
	}
	meta[p.cfg.ProfileMetadataKey] = map[string]any{"tenant": v.Tenant, "subject": v.Subject, "prompt": v.Prompt, "version": v.PromptVersion}
	ev.Envelope.Metadata = meta
	return nil
}
