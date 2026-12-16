package runner_test

import (
	"context"
	rtloop "github.com/lengzhao/agentkit/runtime/loop"
	"strings"
	"testing"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/runtime/runner"
)

// Literal metadata exercises the transport/JSON boundary rather than a setter.
func eventMetadata(explicit bool) map[string]any {
	return map[string]any{"eventDelivery": map[string]any{"type": "resource.changed", "id": "e1", "explicitAgent": explicit}}
}
func TestEventAgentSelectionPreservesLegacyBindings(t *testing.T) {
	for _, tc := range []struct {
		name         string
		meta         map[string]any
		target, want agentkit.AgentID
	}{
		{"legacy", nil, "requested", "bound"},
		{"event without explicit target", eventMetadata(false), "fallback", "bound"},
		{"explicit event", eventMetadata(true), "requested", "requested"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := userEvent("s:1", "event")
			event.Envelope.AgentID = tc.target
			event.Envelope.Metadata = tc.meta
			loop := &agentRecordingLoop{}
			root, err := runner.New(runner.Config{}, runner.Deps{Platform: &scriptedPlatform{events: []agentkit.MessageEvent{event}}, Loop: loop, SessionStore: mapSessionStore{binds: map[agentkit.SessionID]agentkit.AgentID{"s:1": "bound"}}})
			if err != nil {
				t.Fatal(err)
			}
			if err = root.Run(context.Background(), nil); err != nil {
				t.Fatal(err)
			}
			if loop.lastAgent != tc.want {
				t.Fatalf("agent=%q want=%q", loop.lastAgent, tc.want)
			}
		})
	}
}

type eventBusyLoop struct {
	agentRecordingLoop
	steered, superseded int
}

func (l *eventBusyLoop) IsSessionBusy(agentkit.SessionID) bool              { return true }
func (l *eventBusyLoop) Steer(context.Context, agentkit.ModelMessage) error { l.steered++; return nil }
func (l *eventBusyLoop) SupersedePendingForInbound(agentkit.MessageEvent)   { l.superseded++ }
func TestEventDeliveryQueuesInsteadOfSteering(t *testing.T) {
	event := userEvent("s:1", "event")
	event.Envelope.AgentID = "requested"
	event.Envelope.Metadata = eventMetadata(true)
	loop := &eventBusyLoop{}
	runToCompletion(t, runner.Config{}, &scriptedPlatform{events: []agentkit.MessageEvent{event}}, loop)
	if loop.steered != 0 || loop.superseded != 0 || loop.lastAgent != "requested" {
		t.Fatalf("steered=%d superseded=%d agent=%q", loop.steered, loop.superseded, loop.lastAgent)
	}
}
func TestExplicitEventRequiresAgent(t *testing.T) {
	event := userEvent("s:1", "event")
	event.Envelope.Metadata = eventMetadata(true)
	loop := &agentRecordingLoop{}
	platform := &scriptedPlatform{events: []agentkit.MessageEvent{event}}
	runToCompletion(t, runner.Config{}, platform, loop)
	if loop.lastSession != "" {
		t.Fatal("empty explicit target was dispatched")
	}
	if len(platform.sentEvents()) == 0 {
		t.Fatal("missing routing error")
	}
}

type eventTargetAgent struct {
	id   agentkit.AgentID
	runs int
}

func (a *eventTargetAgent) ID() agentkit.AgentID                              { return a.id }
func (a *eventTargetAgent) RunTurn(context.Context, agentkit.TurnInput) error { a.runs++; return nil }
func TestUnknownExplicitEventDoesNotFallBackToBoundAgent(t *testing.T) {
	fallback := &eventTargetAgent{id: "fallback"}
	loop, err := rtloop.New(rtloop.Config{DefaultAgent: "fallback"}, rtloop.Deps{Agents: []agentkit.Agent{fallback}})
	if err != nil {
		t.Fatal(err)
	}
	event := userEvent("s:1", "event")
	event.Envelope.AgentID = "missing"
	event.Envelope.Metadata = eventMetadata(true)
	platform := &scriptedPlatform{events: []agentkit.MessageEvent{event}}
	root, err := runner.New(runner.Config{}, runner.Deps{Platform: platform, Loop: loop, SessionStore: mapSessionStore{binds: map[agentkit.SessionID]agentkit.AgentID{"s:1": "fallback"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = root.Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if fallback.runs != 0 {
		t.Fatal("unknown explicit target silently used bound/default agent")
	}
	var reported bool
	for _, out := range platform.sentEvents() {
		if out.Type == "error" && strings.Contains(string(out.Data), "missing") {
			reported = true
		}
	}
	if !reported {
		t.Fatal("unknown target error not reported")
	}
}

func TestMalformedEventDeliveryRejectedBeforeExecution(t *testing.T) {
	for _, marker := range []any{nil, "untrusted", map[string]any{"type": ""}, map[string]any{"type": "changed", "explicitAgent": "true"}} {
		event := userEvent("s:1", "event")
		event.Envelope.Metadata = map[string]any{"eventDelivery": marker}
		loop := &eventBusyLoop{}
		platform := &scriptedPlatform{events: []agentkit.MessageEvent{event}}
		runToCompletion(t, runner.Config{}, platform, loop)
		if loop.lastSession != "" || loop.steered != 0 || loop.superseded != 0 {
			t.Fatal("malformed marker affected execution")
		}
		var reported bool
		for _, out := range platform.sentEvents() {
			if out.Type == "error" && strings.Contains(string(out.Data), "eventDelivery") {
				reported = true
			}
		}
		if !reported {
			t.Fatal("missing marker validation error")
		}
	}
}

func TestTaskDeliverySteersBusyOnly(t *testing.T) {
	for _, kind := range []string{"task.update", "task.ready"} {
		event := userEvent("s:1", "change")
		event.Envelope.Metadata = map[string]any{"eventDelivery": map[string]any{"type": kind, "id": "e1"}}
		loop := &eventBusyLoop{}
		runToCompletion(t, runner.Config{}, &scriptedPlatform{events: []agentkit.MessageEvent{event}}, loop)
		if loop.steered != 1 || loop.lastSession != "" {
			t.Fatalf("%s: steers=%d session=%q", kind, loop.steered, loop.lastSession)
		}
		if kind == "task.update" {
			idle := &agentRecordingLoop{}
			runToCompletion(t, runner.Config{}, &scriptedPlatform{events: []agentkit.MessageEvent{event}}, idle)
			if idle.lastSession != "" {
				t.Fatal("update woke idle task")
			}
		}
	}
}
