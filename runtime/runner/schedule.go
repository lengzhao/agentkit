package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/lengzhao/agentkit"
	capschedule "github.com/lengzhao/agentkit/cap/schedule"
	capsession "github.com/lengzhao/agentkit/cap/session"
	rtingress "github.com/lengzhao/agentkit/runtime/ingress"
	"github.com/lengzhao/agentkit/runtime/platform/common"
	"github.com/lengzhao/agentkit/runtime/rctx"
	"github.com/lengzhao/agentkit/runtime/telemetry"
)

func attachScheduleRuntimes(ctx context.Context, r *Root, sched *scheduler) []capschedule.Runtime {
	runtimes := r.schedules
	if len(runtimes) == 0 {
		return nil
	}
	submit := r.inboundSubmit(sched)
	for _, rt := range runtimes {
		if rt == nil {
			continue
		}
		go func(rt capschedule.Runtime) {
			if err := rt.Start(ctx, submit); err != nil && ctx.Err() == nil {
				r.reportScheduleError(ctx, err)
			}
		}(rt)
	}
	return runtimes
}

func (r *Root) inboundSubmit(sched *scheduler) capschedule.SubmitFunc {
	return func(ctx context.Context, event agentkit.MessageEvent) error {
		r.handleInbound(ctx, sched, event)
		return nil
	}
}

func (r *Root) routePolicy(event agentkit.MessageEvent) rctx.RoutePolicy {
	protocol := event.Envelope.Route.Platform
	if protocol == "" {
		protocol = rctx.ParseDelivery(rctx.InboundDeliveryID(event), event.Envelope.Actor.UserID).Platform
	}
	return rctx.RoutePolicyForPlatform(protocol, rctx.DefaultRoutePolicy(r.sessionScope))
}

func (r *Root) handleInbound(ctx context.Context, sched *scheduler, event agentkit.MessageEvent) {
	handedOff := false
	defer func() {
		if !handedOff {
			common.ReleaseInboundUploads(event)
		}
	}()
	policy := r.routePolicy(event)
	env := rctx.ResolveEnvelope(event, policy)
	env = rctx.WithMetadataScope(env, r.sessionScope)
	ctx = rctx.ApplyEnvelopeToContext(ctx, env)
	conversation, err := r.resolveConversation(ctx, event, env, policy)
	if err != nil {
		r.reportInboundError(ctx, env, event, err)
		return
	}
	env = env.WithConversation(conversation)
	ctx = rctx.ApplyEnvelopeToContext(ctx, env)
	scoped := event
	scoped.Envelope = env
	delivery, err := rtingress.EventDeliveryFrom(scoped.Envelope.Metadata)
	if err != nil {
		r.reportInboundError(ctx, env, event, err)
		return
	}
	agentID, err := r.resolveAgentID(ctx, scoped, agentkit.SessionID(conversation), delivery)
	if err != nil {
		r.reportInboundError(ctx, env, event, err)
		return
	}
	if agentID != "" {
		scoped.Envelope.AgentID = agentID
		env = env.WithAgentID(agentID)
	}
	// A control event is never a user prompt, even if the session went
	// idle between the platform read and dispatch.
	if delivery != nil && delivery.Type == "task.stop" {
		if r.loop.IsSessionBusy(agentkit.SessionID(conversation)) {
			r.tryStopBusyInbound(ctx, scoped)
		}
		return
	}
	if len(scoped.Reply) > 0 {
		if r.loop.TryDeliverPermission(scoped) {
			return
		}
		slog.Warn("permission reply not delivered",
			"platform", event.Envelope.Route.Instance,
			"user_id", env.Actor.UserID,
			"route", routeLogID(env.Route),
			"conversation", conversation,
		)
		return
	}
	if event.Message.Role != "" && delivery == nil {
		r.loop.SupersedePendingForInbound(scoped)
	}
	if event.Message.Role == "" {
		return
	}
	// Async subagent completion is a new logical turn, not an interruption:
	// never steer it into the running turn (the result would be swallowed or
	// interleaved with the parent's ongoing reply). Let it fall through to the
	// normal sched.submit path below; the scheduler's per-session pending queue
	// serializes it — when the parent is busy it queues and runs as the next
	// Run after the current turn ends, when idle it dispatches immediately.
	// This unifies the slow-child (parent idle) and fast-child (parent busy)
	// cases on a single path, and decouples result delivery from the
	// best-effort progress-card I/O.
	subagentComplete := inboundIsSubagentComplete(scoped)
	// A sequential platform may have observed turn/end before loop teardown
	// clears its busy flag. Preserve that input as a new scheduler request.
	queueTurn, _ := scoped.Envelope.Metadata[agentkit.MetadataQueueTurn].(bool)
	// Task changes steer an active task. Updates alone never start a turn.
	busy := r.loop.IsSessionBusy(agentkit.SessionID(conversation))
	if delivery != nil {
		switch delivery.Type {
		case "task.update":
			if !busy {
				return
			}
			queueTurn = false
		case "task.ready":
			queueTurn = false
		default:
			queueTurn = true
		}
	}
	if busy && !subagentComplete && !queueTurn && len(scoped.Uploads) == 0 && len(scoped.Attachments) == 0 {
		if r.tryStopBusyInbound(ctx, scoped) {
			return
		}
		steerMsg := r.formatInboundEvent(scoped, env).Message
		slog.Info("inbound steered to busy session",
			"platform", event.Envelope.Route.Instance,
			"user_id", env.Actor.UserID,
			"route", routeLogID(env.Route),
			"conversation", conversation,
			"workspace", env.Workspace,
			"agent_id", scoped.Envelope.AgentID,
			"preview", telemetry.SummarizeMessage(steerMsg),
		)
		// Instant ack: the message was accepted into the running turn's queue.
		r.reportTurnSteer(ctx, env, scoped, capsession.SteerOutcomeQueued)
		if reporter, ok := r.loop.(agentkit.SteerReporter); ok {
			// A terminal outcome follows once the agent injects it, an ACP peer
			// acknowledges it, or Loop defers it to the next turn.
			ack := r.turnSteerAck(ctx, env, scoped)
			if err := reporter.SteerEntry(ctx, agentkit.SteerEntry{Message: steerMsg, Ack: ack}); err != nil {
				r.reportInboundError(ctx, env, scoped, err)
			}
			return
		}
		if err := r.loop.Steer(ctx, steerMsg); err != nil {
			r.reportInboundError(ctx, env, scoped, err)
		}
		return
	}
	scoped = r.formatInboundEvent(scoped, env)
	if subagentComplete {
		slog.Info("async subagent follow-up queued",
			"platform", event.Envelope.Route.Instance,
			"user_id", env.Actor.UserID,
			"route", routeLogID(env.Route),
			"conversation", conversation,
			"workspace", env.Workspace,
			"agent_id", scoped.Envelope.AgentID,
			"preview", telemetry.SummarizeMessage(scoped.Message),
		)
	} else {
		slog.Info("inbound turn queued",
			"platform", event.Envelope.Route.Instance,
			"user_id", env.Actor.UserID,
			"route", routeLogID(env.Route),
			"conversation", conversation,
			"workspace", env.Workspace,
			"agent_id", scoped.Envelope.AgentID,
			"preview", telemetry.SummarizeMessage(scoped.Message),
		)
	}
	fmt.Fprintln(os.Stderr)
	emitAgentID := scoped.Envelope.AgentID
	emit := func(ctx context.Context, out agentkit.OutboundEvent) error {
		out.Route = env.Route
		if out.AgentID == "" {
			out.AgentID = emitAgentID
		}
		if out.UserID == "" {
			out.UserID = env.Actor.UserID
		}
		if err := out.RequireDestination(); err != nil {
			return err
		}
		return r.platform.Send(ctx, out)
	}
	handedOff = true
	sched.submit(ctx, agentkit.LoopRequest{
		Event:      scoped,
		Emit:       emit,
		Capability: inboundPermissionCapability(r.platform, scoped, delivery),
	})
}

func routeLogID(route agentkit.RouteRef) string {
	if id, ok := rctx.RouteSessionID(route); ok {
		return string(id)
	}
	return string(route.Kind)
}

func (r *Root) reportInboundError(ctx context.Context, env agentkit.TurnEnvelope, event agentkit.MessageEvent, err error) {
	slog.Error("inbound routing failed",
		"conversation", env.Conversation,
		"route", routeLogID(env.Route),
		"err", err,
	)
	out := rctx.OutboundFromEnvelope(env, "error", json.RawMessage(fmt.Sprintf(`{"error":%q}`, err.Error())))
	out.AgentID = event.Envelope.AgentID
	_ = r.platform.Send(ctx, out)
}

func (r *Root) reportScheduleError(_ context.Context, err error) {
	slog.Error("schedule runtime failed", "err", err)
}

// turnSteerAck builds the terminal-outcome reporter for one folded inbound
// message. The runner has already reported SteerOutcomeQueued; this second event
// carries wherever the message actually landed (injected mid-turn, deferred to
// the next turn, or rejected). It fires at most once and drops a redundant
// queued.
func (r *Root) turnSteerAck(ctx context.Context, env agentkit.TurnEnvelope, event agentkit.MessageEvent) agentkit.SteerAck {
	var once sync.Once
	// The ack can fire after the turn (and its context) is gone: an agent injects
	// at a step boundary, or an ACP steering worker settles late. Detach from the
	// turn's cancellation so the platform notice still goes out.
	return func(outcome string) {
		if outcome == "" || outcome == capsession.SteerOutcomeQueued {
			return
		}
		once.Do(func() {
			go func() {
				sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer cancel()
				r.reportTurnSteer(sendCtx, env, event, outcome)
			}()
		})
	}
}

// reportTurnSteer emits one turn/steer event for a folded inbound message. The
// event carries the steered message's own route, so platforms acknowledge that
// exact message (Lark/Slack swap its in-flight reaction emoji) rather than the
// running turn's trigger message. Best effort: a failed send never blocks
// steering.
func (r *Root) reportTurnSteer(ctx context.Context, env agentkit.TurnEnvelope, event agentkit.MessageEvent, outcome string) {
	data := capsession.TurnSteerData{
		Outcome:   outcome,
		SessionID: string(rctx.ConversationFromEvent(event)),
		AgentID:   string(event.Envelope.AgentID),
		UserID:    env.Actor.UserID,
		Preview:   clampSteerPreview(telemetry.SummarizeMessage(event.Message)),
	}
	out := rctx.OutboundFromEnvelope(env, agentkit.EventTurnSteer, rctx.MarshalOutboundData(data))
	out.AgentID = event.Envelope.AgentID
	if err := r.platform.Send(ctx, out); err != nil {
		slog.Debug("reporting turn steer failed",
			"platform", event.Envelope.Route.Instance,
			"route", routeLogID(env.Route),
			"outcome", outcome,
			"err", err,
		)
	}
}

// turnSteerPreviewRunes bounds the excerpt carried on the wire so a pasted
// document does not travel through every platform adapter.
const turnSteerPreviewRunes = 200

// clampSteerPreview trims the steered message summary to turnSteerPreviewRunes.
func clampSteerPreview(s string) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= turnSteerPreviewRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:turnSteerPreviewRunes])) + "…"
}

func (r *Root) tryStopBusyInbound(ctx context.Context, event agentkit.MessageEvent) bool {
	text := inboundPlainText(event.Message)
	name, args, ok := common.ParseSlashCommand(text)
	if !ok || name != "stop" || strings.TrimSpace(args) != "" {
		return false
	}
	out, err := stopCommand{loop: r.loop, store: r.sessionStore}.CommandExec(ctx, "")
	if err != nil {
		slog.Error("stop command failed",
			"platform", event.Envelope.Route.Instance,
			"user_id", event.Envelope.Actor.UserID,
			"err", err,
		)
		return true
	}
	if out != "" {
		slog.Info("stop command", "platform", event.Envelope.Route.Instance, "reply", out)
	}
	return true
}

func inboundPlainText(msg agentkit.ModelMessage) string {
	var b strings.Builder
	for _, part := range msg.Content {
		if part.Type == "text" {
			b.WriteString(part.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

func inboundIsSubagentComplete(event agentkit.MessageEvent) bool {
	if event.Envelope.Metadata == nil {
		return false
	}
	v, ok := event.Envelope.Metadata["subagent_complete"].(bool)
	return ok && v
}
