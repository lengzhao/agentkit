package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/cap/ingress"
	"github.com/lengzhao/agentkit/cap/permission"
	capschedule "github.com/lengzhao/agentkit/cap/schedule"
	captelemetry "github.com/lengzhao/agentkit/cap/telemetry"
	"github.com/lengzhao/agentkit/cap/workspace"
	"github.com/lengzhao/agentkit/runtime/platform/common"
	"github.com/lengzhao/agentkit/runtime/rctx"
	"github.com/lengzhao/agentkit/runtime/session/sessctx"
	rttelemetry "github.com/lengzhao/agentkit/runtime/telemetry"
	"github.com/lengzhao/pluginkit/build"
)

type Config struct {
	// ShutdownTimeoutSeconds bounds how long shutdown waits for in-flight turns
	// to finish on normal exit (e.g. platform EOF). 0 waits indefinitely.
	// SIGINT/SIGTERM use immediate abandon (see shutdownGraceSecondsOnSignal).
	ShutdownTimeoutSeconds int `json:"shutdownTimeoutSeconds"`
	// ShutdownGraceSecondsOnSignal caps wait after SIGINT/SIGTERM once in-flight
	// turns are cancelled. 0 abandons immediately (default).
	ShutdownGraceSecondsOnSignal int `json:"shutdownGraceSecondsOnSignal"`
	// SessionScope collapses platform delivery SessionIDs for Loop locking and
	// history: "channel" (default), "thread", or "user".
	SessionScope string `json:"sessionScope"`
	// MaxConcurrentTurns caps how many turns run at once across distinct effective
	// sessions. Zero leaves cross-session concurrency uncapped. Ordering within one session is always preserved.
	MaxConcurrentTurns int `json:"maxConcurrentTurns"`
	// Inject lists fields prepended to each inbound user message as
	// [meta sender_id=... timestamp="..." task_id="..." ...].
	// Built-in tokens: sender_id, sender_name, sender_email, mentions, platform, chat_id, thread_id,
	// timestamp, task_id, trace_id, language, custom.*, or any Metadata key.
	// L0 config.base.yaml defaults to sender_id, sender_name, timestamp; inject: [] disables.
	Inject []string `json:"inject"`
	// DefaultTimezone is the fallback IANA timezone for inject timestamp when the
	// platform does not implement UserTimezoneProvider.
	DefaultTimezone string `json:"defaultTimezone"`
}

type Deps struct {
	Platform     agentkit.Platform         `json:"platform"`
	Loop         agentkit.Loop             `json:"loop"`
	SessionStore agentkit.SessionStore     `json:"sessionStore,omitempty"`
	Workspace    workspace.Service         `json:"workspace,omitempty"`
	Schedules    []capschedule.Runtime     `json:"schedules,omitempty"`
	Init         []agentkit.AppInitializer `json:"init,omitempty"`
	Telemetry    captelemetry.Exporter     `json:"telemetry,omitempty"`
}

type Root struct {
	platform              agentkit.Platform
	loop                  agentkit.Loop
	sessionStore          agentkit.SessionStore
	workspace             workspace.Service
	schedules             []capschedule.Runtime
	telemetry             captelemetry.Exporter
	sessionScope          agentkit.SessionScope
	maxConcurrent         int
	shutdownTimeout       time.Duration
	shutdownGraceOnSignal time.Duration
	inject                []string
	defaultTimezone       string
	shutdownHooks         []func()
	shutdownHooksOnce     sync.Once
}

// New registers runner: Root plugin: connects Platform to Loop and owns process lifecycle.
//
// Best practices:
//   - Platforms emit delivery SessionIDs; runner applies sessionScope and agent routing before dispatch.
//   - Ordering within a session is preserved at any concurrency; only cross-session turns overlap.
//   - A panicking or failing turn is reported on its session and never kills the process.
//
// SetDefaults implements pluginkit.Defaulter.
func (c *Config) SetDefaults() {

}

// Validate implements pluginkit.Validator.
func (c *Config) Validate() error {
	if c.MaxConcurrentTurns < 0 {
		return fmt.Errorf("runner maxConcurrentTurns must not be negative")
	}
	if c.ShutdownTimeoutSeconds < 0 {
		return fmt.Errorf("runner shutdownTimeoutSeconds must not be negative")
	}
	if c.ShutdownGraceSecondsOnSignal < 0 {
		return fmt.Errorf("runner shutdownGraceSecondsOnSignal must not be negative")
	}
	switch agentkit.SessionScope(strings.ToLower(strings.TrimSpace(c.SessionScope))) {
	case "", agentkit.SessionScopeChannel, agentkit.SessionScopeThread, agentkit.SessionScopeUser:
		return nil
	default:
		return fmt.Errorf("runner sessionScope must be channel, thread, or user, got %q", c.SessionScope)
	}
}

func New(cfg Config, deps Deps) (agentkit.Runner, error) {
	if deps.Platform == nil {
		return nil, fmt.Errorf("runner requires platform")
	}
	if deps.Loop == nil {
		return nil, fmt.Errorf("runner requires loop")
	}
	cfg.SetDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	exp := deps.Telemetry
	if exp == nil {
		exp = rttelemetry.Noop
	}
	maxConcurrent := cfg.MaxConcurrentTurns
	var shutdownTimeout time.Duration
	if cfg.ShutdownTimeoutSeconds > 0 {
		shutdownTimeout = time.Duration(cfg.ShutdownTimeoutSeconds) * time.Second
	}
	var shutdownGraceOnSignal time.Duration
	if cfg.ShutdownGraceSecondsOnSignal > 0 {
		shutdownGraceOnSignal = time.Duration(cfg.ShutdownGraceSecondsOnSignal) * time.Second
	}
	return &Root{
		platform:              deps.Platform,
		loop:                  deps.Loop,
		sessionStore:          resolveRunnerSessionStore(deps),
		workspace:             deps.Workspace,
		schedules:             deps.Schedules,
		telemetry:             exp,
		sessionScope:          rctx.ParseScope(cfg.SessionScope),
		maxConcurrent:         maxConcurrent,
		shutdownTimeout:       shutdownTimeout,
		shutdownGraceOnSignal: shutdownGraceOnSignal,
		inject:                normalizeInjectAllowlist(cfg.Inject),
		defaultTimezone:       strings.TrimSpace(cfg.DefaultTimezone),
	}, nil
}

func resolveRunnerSessionStore(deps Deps) agentkit.SessionStore {
	if deps.SessionStore != nil {
		return deps.SessionStore
	}
	catalog, ok := deps.Loop.(agentkit.AgentCatalogLoop)
	if !ok {
		return nil
	}
	for _, ag := range catalog.Agents() {
		if store := agentSessionStore(ag); store != nil {
			return store
		}
	}
	return nil
}

func agentSessionStore(ag agentkit.Agent) agentkit.SessionStore {
	src, ok := ag.(agentkit.AgentSessionStore)
	if !ok {
		return nil
	}
	return src.SessionStore()
}

// BindPlatformInstances connects platform aggregators to their named leaves
// before any initializer, schedule or receive loop can use their routes.
func BindPlatformInstances(result *build.Result) error {
	instances := build.CollectInstances[agentkit.Platform](result)
	for _, collector := range build.Collect[build.ContributionsSetter[build.TypedInstance[agentkit.Platform]]](result) {
		if err := collector.SetContributions(instances); err != nil {
			return err
		}
	}
	return nil
}

func (r *Root) Run(ctx context.Context, result *build.Result) error {
	if err := BindPlatformInstances(result); err != nil {
		return err
	}
	if err := attachCommands(result); err != nil {
		return err
	}
	r.collectShutdownHooks(result)
	if err := runAppInit(ctx, result); err != nil {
		return err
	}
	sched := newScheduler(r.maxConcurrent, r.dispatch, r.reportTurnError)
	submit := r.inboundSubmit(sched)
	bindSubagentSubmit(result, submit)
	defer func() {
		r.shutdownDrain(sched, ctx)
	}()

	runtimes := attachScheduleRuntimes(ctx, r, sched)
	slog.Info("runner ready",
		"session_scope", r.sessionScope,
		"max_concurrent_turns", r.maxConcurrent,
		"schedule_runtimes", len(runtimes),
		"shutdown_timeout", r.shutdownTimeout.String(),
	)

	recvDone := make(chan error, 1)
	go r.receiveLoop(ctx, sched, recvDone, len(runtimes) > 0)

	err := <-recvDone
	if err == nil {
		return nil
	}
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (r *Root) shutdownDrain(sched *scheduler, ctx context.Context) {
	if ctx.Err() != nil {
		r.runShutdownHooks()
		r.loop.CancelAllInFlight("shutdown")
		slog.Info("shutdown: signal received, stopping in-flight work", "grace", r.shutdownGraceOnSignal.String())
		sched.wait(r.shutdownGraceOnSignal)
		sched.stop()
		r.stopLoop(ctx)
		return
	}
	if r.shutdownTimeout > 0 {
		slog.Info("shutdown: waiting for in-flight turns", "timeout", r.shutdownTimeout.String())
		sched.wait(r.shutdownTimeout)
		sched.stop()
		r.stopLoop(ctx)
		return
	}
	slog.Info("shutdown: waiting for in-flight turns", "timeout", "unlimited")
	sched.wait(-1)
	sched.stop()
	r.stopLoop(ctx)
}

// stopLoop retires per-session Control owner goroutines when the loop
// implementation exposes Stop (loop/default does). Called after the scheduler
// has drained so no Dispatch will touch a closed Control.
func (r *Root) stopLoop(ctx context.Context) {
	if s, ok := r.loop.(interface{ Stop(context.Context) error }); ok {
		if err := s.Stop(ctx); err != nil {
			slog.Debug("shutdown: loop stop", "err", err)
		}
	}
}

// receiveLoop reads inbound events without holding concurrency slots. Permission
// replies are delivered immediately; new turns are queued for the scheduler.
// When keepAlive is true, platform EOF keeps the process serving schedule runtimes.
func (r *Root) receiveLoop(ctx context.Context, sched *scheduler, done chan<- error, keepAlive bool) {
	for {
		event, err := r.platform.Receive(ctx)
		if err != nil {
			if ctx.Err() != nil {
				slog.Info("platform receive stopped", "reason", ctx.Err())
			}
			if keepAlive && errors.Is(err, io.EOF) {
				slog.Info("platforms closed; waiting for shutdown signal while schedules run")
				<-ctx.Done()
				done <- ctx.Err()
				return
			}
			done <- err
			return
		}
		// A host may withdraw an Agent while Receive is returning a wake.
		// Never schedule the late event on an already retired runner.
		if err := ctx.Err(); err != nil {
			common.ReleaseInboundUploads(event)
			done <- err
			return
		}
		r.handleInbound(ctx, sched, event)
	}
}

// reportTurnError surfaces a failed turn on its own session's channel and keeps
// the process serving. A turn failure is never fatal to the runner.
func (r *Root) reportTurnError(ctx context.Context, req agentkit.LoopRequest, err error) {
	deliveryID := rctx.DeliveryFromEnvelope(req.Event.Envelope)
	conversation := rctx.ConversationFromLoopRequest(req)
	slog.Error("loop dispatch failed",
		"session_id", conversation,
		"delivery_session_id", deliveryID,
		"agent_id", req.Event.Envelope.AgentID,
		"err", err,
	)
	out := rctx.OutboundFromEnvelope(req.Event.Envelope, "error", json.RawMessage(fmt.Sprintf(`{"error":%q}`, err.Error())))
	out.AgentID = req.Event.Envelope.AgentID
	if sendErr := r.platform.Send(ctx, out); sendErr != nil {
		slog.Error("reporting turn error failed", "session_id", deliveryID, "err", sendErr)
	}
}

// dispatch turns a panicking turn into an ordinary turn error. A long-running
// process must not die because one tool call hit a nil map: the panic is logged
// with its stack, reported on the session's error channel, and the loop moves to
// the next event. The interrupted turn leaves an unterminated turn/start behind,
// which the agent repairs on its next turn.
func (r *Root) dispatch(ctx context.Context, req agentkit.LoopRequest) (err error) {
	defer common.ReleaseInboundUploads(req.Event)
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		slog.Error("turn panicked",
			"session_id", rctx.ConversationFromLoopRequest(req),
			"delivery_session_id", rctx.DeliveryFromEnvelope(req.Event.Envelope),
			"agent_id", req.Event.Envelope.AgentID,
			"panic", fmt.Sprint(recovered),
			"stack", string(debug.Stack()),
		)
		err = fmt.Errorf("turn panicked: %v", recovered)
	}()
	ctx = rctx.ApplyEnvelopeToContext(ctx, req.Event.Envelope)
	ws := r.workspace
	if ws == nil {
		ws = req.Event.IngressWorkspace
	}
	ctx, err = sessctx.Prepare(ctx, r.sessionStore, ws)
	if err != nil {
		return err
	}
	req.Event, err = common.PrepareInboundAttachments(ctx, ws, req.Event)
	if err != nil {
		return err
	}
	return r.loop.Dispatch(ctx, req)
}

func attachCommands(result *build.Result) error {
	providers := make([]agentkit.CommandProvider, 0)
	for _, inst := range build.CollectInstances[agentkit.CommandProvider](result) {
		if inst.Value != nil {
			providers = append(providers, agentkit.CommandProviderInstance{CommandProvider: inst.Value, ID: inst.ID})
		}
	}
	err := build.WireContributions(
		result,
		func(collector agentkit.CommandCollector, _ []agentkit.CommandProvider) error {
			return collector.SetCommands(providers)
		},
	)
	if errors.Is(err, build.ErrNoContributionsCollector) {
		// Headless platforms (worker, timer, cron) do not wire a commands registry.
		return nil
	}
	return err
}

// collectShutdownHooks gathers ShutdownHookProvider contributions so plugins
// with background work can stop it on shutdown without the runner importing them.
func (r *Root) collectShutdownHooks(result *build.Result) {
	for _, provider := range build.Collect[agentkit.ShutdownHookProvider](result) {
		if provider == nil {
			continue
		}
		r.shutdownHooks = append(r.shutdownHooks, provider.ShutdownHooks()...)
	}
}

func (r *Root) runShutdownHooks() {
	r.shutdownHooksOnce.Do(func() {
		for _, fn := range r.shutdownHooks {
			if fn != nil {
				fn()
			}
		}
	})
}

func (r *Root) Stop(ctx context.Context) error {
	r.runShutdownHooks()
	if r.telemetry == nil {
		return nil
	}
	return r.telemetry.Shutdown(ctx)
}

// Loop exposes the turn scheduler so RPC/TUI integrations can steer or queue
// follow-ups; agentkit.Loop already carries Steer/FollowUp.
func (r *Root) Loop() agentkit.Loop { return r.loop }

// SessionStore returns the durable session backend used for routing and bindings.
func (r *Root) SessionStore() agentkit.SessionStore { return r.sessionStore }

func permissionCapability(platform agentkit.Platform, platformID string) permission.Capability {
	if router, ok := platform.(permission.CapabilityRouter); ok && platformID != "" {
		return router.PermissionCapabilityFor(platformID)
	}
	if c, ok := platform.(permission.Capable); ok {
		return c.PermissionCapability()
	}
	return permission.Capability{Interactive: false}
}

// inboundPermissionCapability resolves platform permission behavior for one inbound
// event. Schedule-fired turns stay non-interactive even when delivery routes back
// to an interactive platform (e.g. chat-api for send), so cron jobs never block on
// ask_user.
func inboundPermissionCapability(platform agentkit.Platform, event agentkit.MessageEvent, delivery *ingress.EventDelivery) permission.Capability {
	cap := permissionCapability(platform, event.Envelope.Route.Instance)
	if delivery != nil && !delivery.AllowInteraction {
		cap.Interactive = false
	}
	if capschedule.IsFireTurn(event.Envelope.Metadata) {
		cap.Interactive = false
	}
	return cap
}

var _ agentkit.Runner = (*Root)(nil)
