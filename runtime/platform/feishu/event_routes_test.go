package feishu

import (
	"context"
	"strings"
	"testing"
	"time"

	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/cap/ingress"
	caplarkevent "github.com/lengzhao/agentkit/cap/larkevent"
	rtingress "github.com/lengzhao/agentkit/runtime/ingress"
	"github.com/lengzhao/agentkit/runtime/platform/common"
)

func TestEventRouteSelectsAgentAndPreservesLegacy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		routes map[string]common.EventRoute
		want   agentkit.AgentID
		marked bool
	}{
		{"legacy", nil, "fallback", false},
		{"default", map[string]common.EventRoute{"changed": {}}, "fallback", true},
		{"explicit", map[string]common.EventRoute{"changed": {AgentID: "worker"}}, "worker", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &Platform{platformTag: "lark", agentID: "fallback", cfg: Config{EventRoutes: tc.routes}, inbox: common.NewInbox(1), dedup: &common.MessageDedup{}, forwardToAgent: map[string]bool{"legacy": true}}
			p.SetPlatformInstance("lark1")
			p.userProfileCache.Store("u", feishuUserProfileEntry{})
			defer p.ingressExecutor().Stop(context.Background())
			route := &customEventRoute{toAgent: true}
			if tc.marked {
				route = p.customEventRoutes()["changed"]
				if route == nil {
					t.Fatal("new route not registered")
				}
			}
			if err := p.dispatchCustomEvent("changed", route, &larkevent.EventReq{Body: []byte(`{"header":{"event_id":"e1","event_type":"changed"},"event":{"chat_id":"c","open_id":"u"}}`)}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			event, err := p.inbox.Receive(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if event.Envelope.AgentID != tc.want || event.Envelope.Route.Instance != "lark1" {
				t.Fatalf("envelope=%+v", event.Envelope)
			}
			delivery, err := rtingress.EventDeliveryFrom(event.Envelope.Metadata)
			if err != nil || (delivery != nil) != tc.marked {
				t.Fatalf("delivery=%+v err=%v", delivery, err)
			}
			if delivery != nil && (delivery.ID != "e1" || delivery.AllowInteraction || delivery.ExplicitAgent != (tc.want == "worker")) {
				t.Fatalf("delivery=%+v", delivery)
			}
		})
	}
}
func TestEventRouteConfigurationRejectsOverlapAndBuiltins(t *testing.T) {
	for _, cfg := range []Config{
		{AppID: "a", AppSecret: "s", ForwardEventsToAgent: []string{"changed"}, EventRoutes: map[string]common.EventRoute{"changed": {}}},
		{AppID: "a", AppSecret: "s", EventRoutes: map[string]common.EventRoute{"im.message.receive_v1": {}}},
	} {
		if err := cfg.Validate(); err == nil {
			t.Fatal("invalid event route accepted")
		}
	}
}
func TestNewEventForwardReportsQueueRejection(t *testing.T) {
	p := &Platform{platformTag: "lark", inbox: common.NewInbox(1), cfg: Config{EventRoutes: map[string]common.EventRoute{"changed": {}}}}
	p.inbox.Push(context.Background(), agentkit.MessageEvent{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := p.forwardEventToAgent(ctx, customEvent{Event: caplarkevent.Event{Type: "changed", ChatID: "c"}}); err == nil {
		t.Fatal("queue failure hidden")
	}
}

func TestEventRoutesAreIndependentOfChatFilters(t *testing.T) {
	for _, tc := range []struct {
		name     string
		newRoute bool
		chat     string
	}{
		{"new private", true, ""}, {"new group", true, "c"}, {"legacy private", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{}
			if tc.newRoute {
				cfg.EventRoutes = map[string]common.EventRoute{"changed": {}}
			}
			p := &Platform{platformTag: "lark", groupOnly: true, allowFrom: "other-user", allowChat: "other-chat", cfg: cfg, inbox: common.NewInbox(1)}
			p.userProfileCache.Store("u", feishuUserProfileEntry{})
			if err := p.forwardEventToAgent(context.Background(), customEvent{Event: caplarkevent.Event{Type: "changed", UserID: "u", ChatID: tc.chat}}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			event, err := p.inbox.Receive(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if event.Envelope.Actor.UserID != "u" {
				t.Fatalf("actor=%+v", event.Envelope.Actor)
			}
		})
	}
}

func TestEventRoutesHonorExplicitPolicyFilter(t *testing.T) {
	p := &Platform{platformTag: "lark", cfg: Config{EventRoutes: map[string]common.EventRoute{"changed": {}}}, dedup: &common.MessageDedup{}, inbox: common.NewInbox(1)}
	filtered := make(chan struct{})
	p.inboundPolicy = testIngressPolicy(func(_ context.Context, in ingress.Input) (ingress.Decision, error) {
		if in.Kind != ingress.Event || in.Type != "changed" {
			t.Errorf("unexpected input: %+v", in)
		}
		close(filtered)
		return ingress.Decision{Agent: ingress.Skip}, nil
	})
	defer p.ingressExecutor().Stop(context.Background())
	if err := p.dispatchCustomEvent("changed", p.customEventRoutes()["changed"], &larkevent.EventReq{Body: []byte(`{"header":{"event_id":"filtered","event_type":"changed"},"event":{"chat_id":"c","open_id":"u"}}`)}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	select {
	case <-filtered:
	case <-ctx.Done():
		t.Fatal("policy not invoked")
	}
	emptyCtx, emptyCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer emptyCancel()
	if _, err := p.inbox.Receive(emptyCtx); err == nil {
		t.Fatal("explicitly filtered event reached inbox")
	}
}

func TestForwardEventAgentSuffix(t *testing.T) {
	const kind = "minutes.minute.generated_v1"
	c := Config{AppID: "a", AppSecret: "s", ForwardEventsToAgent: []string{kind}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.ForwardEventsToAgent = []string{"drive.file.created_v1", kind + ":claude"}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "eventRoutes") {
		t.Fatalf("expected migration hint, got %v", err)
	}
	c.ForwardEventsToAgent = nil
	c.EventRoutes = map[string]common.EventRoute{kind: {AgentID: "claude"}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}
