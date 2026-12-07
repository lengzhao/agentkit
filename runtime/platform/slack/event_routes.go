package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/cap/ingress"
	rtingress "github.com/lengzhao/agentkit/runtime/ingress"
	"github.com/lengzhao/agentkit/runtime/platform/common"
	"github.com/lengzhao/agentkit/runtime/rctx"
	"github.com/slack-go/slack/socketmode"
)

func (p *Platform) eventExecutor() *common.KeyedExecutor {
	p.eventOnce.Do(func() { p.eventWork = common.NewKeyedExecutor(8, 256) })
	return p.eventWork
}

// routeBusinessEvent reads only a native Events API payload. It never treats
// fields named agentId/metadata in external data as execution instructions.
func (p *Platform) routeBusinessEvent(raw []byte) (bool, error) {
	if len(p.cfg.EventRoutes) == 0 {
		return false, nil
	}
	var envelope struct {
		Type  string          `json:"type"`
		ID    string          `json:"event_id"`
		Event json.RawMessage `json:"event"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return false, err
	}
	if envelope.Type != "event_callback" {
		return false, nil
	}
	var fields struct {
		Type    string          `json:"type"`
		Channel json.RawMessage `json:"channel"`
		User    string          `json:"user"`
		Thread  string          `json:"thread_ts"`
	}
	if err := json.Unmarshal(envelope.Event, &fields); err != nil {
		return false, err
	}
	rule, enabled := p.cfg.EventRoutes[fields.Type]
	if !enabled {
		return false, nil
	}
	// Native message/control types have their own path even for directly
	// constructed platforms that bypass configuration validation.
	switch fields.Type {
	case "message", "app_mention", "assistant_thread_started":
		return false, nil
	}
	var channel string
	if json.Unmarshal(fields.Channel, &channel) != nil {
		var object struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(fields.Channel, &object) == nil {
			channel = object.ID
		}
	}
	if channel == "" {
		return true, fmt.Errorf("slack event %s has no known channel", fields.Type)
	}
	payload := append(json.RawMessage(nil), envelope.Event...)
	target := agentkit.AgentID(strings.TrimSpace(string(rule.AgentID)))
	d := delivery{channel: channel, threadTS: fields.Thread, directMessage: isDirectMessageChannel(channel, ""), sessionID: agentkit.SessionID(p.buildSessionKey(channel, fields.User, fields.Thread))}
	id := ""
	if envelope.ID != "" {
		id = "event:" + envelope.ID
	}
	_, err := p.eventDedup.Admit(id, func() error {
		return p.eventExecutor().Submit(channel, func(ctx context.Context) {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			if ctx.Err() != nil {
				return
			}
			var formatted bytes.Buffer
			if err := json.Indent(&formatted, payload, "", "  "); err != nil {
				formatted.Write(payload)
			}
			agentID := p.agentID
			if target != "" {
				agentID = target
			}
			event := rctx.WithInboundRoute(agentkit.MessageEvent{Envelope: agentkit.TurnEnvelope{AgentID: agentID, Actor: agentkit.ActorRef{UserID: fields.User}}, Message: agentkit.ModelMessage{Role: "user", Content: []agentkit.ContentPart{{Type: "text", Text: "[事件] " + fields.Type + "\n" + formatted.String()}}}}, p.inboundRoute(d, fields.User))
			event = rtingress.WithEventDelivery(event, ingress.EventDelivery{Type: fields.Type, ID: envelope.ID, ExplicitAgent: target != ""})
			p.deliveries.Store(d.sessionID, d)
			if err := p.inbox.Push(ctx, event); err != nil {
				slog.Warn("slack: event inbox rejected", "event_id", envelope.ID, "error", err)
			}
		})
	})
	return true, err
}

// routeUnknownBusinessEvent handles Events API types absent from the SDK's
// static event map. The SDK supplies the original authenticated socket frame;
// accepting this path does not add an unsigned HTTP ingress.
func (p *Platform) routeUnknownBusinessEvent(bad *socketmode.ErrorBadMessage) {
	if bad == nil {
		return
	}
	var request socketmode.Request
	if json.Unmarshal(bad.Message, &request) != nil || request.Type != socketmode.RequestTypeEventsAPI {
		return
	}
	handled, err := p.routeBusinessEvent(request.Payload)
	if err != nil {
		slog.Warn("slack: business event rejected", "error", err)
		return
	}
	if handled && p.socket != nil {
		p.socket.Ack(request)
	}
}
