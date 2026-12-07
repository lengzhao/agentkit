package slack

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lengzhao/agentkit"
	rtingress "github.com/lengzhao/agentkit/runtime/ingress"
	"github.com/lengzhao/agentkit/runtime/platform/common"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"
)

func businessPayload(id string) []byte {
	return []byte(`{"type":"event_callback","token":"secret","event_id":"` + id + `","event":{"type":"channel_archive","channel":"C1","user":"U1"}}`)
}
func TestSlackEventRouteUsesInboxAndOptionalAgent(t *testing.T) {
	for _, target := range []agentkit.AgentID{"", "worker"} {
		t.Run(string(target), func(t *testing.T) {
			p := &Platform{agentID: "fallback", cfg: Config{EventRoutes: map[string]common.EventRoute{"channel_archive": {AgentID: target}}}, inbox: common.NewInbox(2)}
			p.SetPlatformInstance("slack1")
			defer p.eventExecutor().Stop(context.Background())
			ev := socketmode.Event{Type: socketmode.EventTypeEventsAPI, Data: slackevents.EventsAPIEvent{Type: slackevents.CallbackEvent}, Request: &socketmode.Request{Payload: businessPayload("E1")}}
			p.handleEvent(context.Background(), ev)
			p.handleEvent(context.Background(), ev)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			event, err := p.inbox.Receive(ctx)
			if err != nil {
				t.Fatal(err)
			}
			want := target
			if want == "" {
				want = "fallback"
			}
			if event.Envelope.AgentID != want || event.Envelope.Route.Instance != "slack1" {
				t.Fatalf("envelope=%+v", event.Envelope)
			}
			delivery, err := rtingress.EventDeliveryFrom(event.Envelope.Metadata)
			if err != nil || delivery == nil || delivery.ID != "E1" || delivery.ExplicitAgent != (target != "") {
				t.Fatalf("delivery=%+v err=%v", delivery, err)
			}
			if strings.Contains(event.Message.Content[0].Text, "secret") {
				t.Fatal("outer verification token leaked into prompt")
			}
			p.eventExecutor().Stop(context.Background())
			ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Millisecond)
			defer cancel2()
			if _, err = p.inbox.Receive(ctx2); err == nil {
				t.Fatal("duplicate event dispatched")
			}
		})
	}
}
func TestSlackUnknownSDKEventCanUseRawEnvelope(t *testing.T) {
	p := &Platform{cfg: Config{EventRoutes: map[string]common.EventRoute{"custom_business_event": {}}}, inbox: common.NewInbox(1)}
	defer p.eventExecutor().Stop(context.Background())
	payload := strings.ReplaceAll(string(businessPayload("E2")), "channel_archive", "custom_business_event")
	raw, _ := json.Marshal(map[string]any{"type": "events_api", "envelope_id": "socket-id", "payload": json.RawMessage(payload)})
	p.handleEvent(context.Background(), socketmode.Event{Type: socketmode.EventTypeErrorBadMessage, Data: &socketmode.ErrorBadMessage{Message: raw}})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := p.inbox.Receive(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestSlackBusinessRouteRequiresKnownChannel(t *testing.T) {
	p := &Platform{cfg: Config{EventRoutes: map[string]common.EventRoute{"channel_archive": {}}}, inbox: common.NewInbox(1)}
	defer p.eventExecutor().Stop(context.Background())
	if handled, err := p.routeBusinessEvent([]byte(`{"type":"event_callback","event":{"type":"channel_archive","user":"U1"}}`)); !handled || err == nil {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
}

func TestSlackEventRoutesAreIndependentOfChatFilters(t *testing.T) {
	for _, tc := range []struct{ name, user, bot string }{
		{"user", "U1", ""}, {"self", "UBOT", ""}, {"bot", "U1", "B1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &Platform{botUserID: "UBOT", cfg: Config{AllowFrom: "other-user", AllowChannels: "other-channel", EventRoutes: map[string]common.EventRoute{"channel_archive": {}}}, inbox: common.NewInbox(1)}
			defer p.eventExecutor().Stop(context.Background())
			raw, _ := json.Marshal(map[string]any{"type": "event_callback", "event": map[string]any{"type": "channel_archive", "channel": "C1", "user": tc.user, "bot_id": tc.bot}})
			if handled, err := p.routeBusinessEvent(raw); !handled || err != nil {
				t.Fatalf("handled=%v err=%v", handled, err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			event, err := p.inbox.Receive(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if event.Envelope.Actor.UserID != tc.user {
				t.Fatalf("actor=%+v", event.Envelope.Actor)
			}
		})
	}
}

func TestSlackUnconfiguredBusinessEventDoesNotDispatch(t *testing.T) {
	p := &Platform{cfg: Config{EventRoutes: map[string]common.EventRoute{"channel_rename": {}}}, inbox: common.NewInbox(1)}
	if handled, err := p.routeBusinessEvent(businessPayload("disabled")); handled || err != nil {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := p.inbox.Receive(ctx); err == nil {
		t.Fatal("unconfigured event dispatched")
	}
}

func TestSlackEventRoutesRejectBuiltins(t *testing.T) {
	for _, kind := range []string{"message", "app_mention", "assistant_thread_started"} {
		cfg := Config{BotToken: "test", AppToken: "test", EventRoutes: map[string]common.EventRoute{kind: {}}}
		if err := cfg.Validate(); err == nil {
			t.Fatalf("accepted built-in %s", kind)
		}
	}
}

func TestSlackRejectedEventQueueDoesNotConsumeDedup(t *testing.T) {
	p := &Platform{cfg: Config{EventRoutes: map[string]common.EventRoute{"channel_archive": {}}}, inbox: common.NewInbox(1)}
	p.eventOnce.Do(func() { p.eventWork = common.NewKeyedExecutor(1, 1) })
	defer p.eventExecutor().Stop(context.Background())
	started, release, drained := make(chan struct{}), make(chan struct{}), make(chan struct{})
	p.eventExecutor().Submit("busy", func(context.Context) { close(started); <-release })
	<-started
	p.eventExecutor().Submit("busy", func(context.Context) { close(drained) })
	if _, err := p.routeBusinessEvent(businessPayload("retry")); !errors.Is(err, common.ErrExecutorFull) {
		t.Fatalf("err=%v", err)
	}
	close(release)
	<-drained
	deadline := time.After(time.Second)
	for {
		_, err := p.routeBusinessEvent(businessPayload("retry"))
		if err == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("event remained unadmittable")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := p.inbox.Receive(ctx); err != nil {
		t.Fatal(err)
	}
}
