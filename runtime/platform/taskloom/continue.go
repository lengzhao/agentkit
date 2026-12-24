package taskloom

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/lengzhao/agentkit"
	capsession "github.com/lengzhao/agentkit/cap/session"
	"github.com/lengzhao/agentkit/runtime/rctx"
)

// Receive owns live task state. Send updates the durable snapshot under endMu.
// turnEnd is one EventTurnEnd as Send saw it.
type turnEnd struct {
	channel                      string
	at                           time.Time
	shutdown                     bool
	confirmed                    bool
	cancelled, failed, permanent bool
}

// Persist before acknowledging Send, even during a feed outage or shutdown.
func (p *Platform) turnEnded(out agentkit.OutboundEvent, failed bool) error {
	target, ok := rctx.RouteTargetFromRoute(out.Route)
	if !ok || target.ChannelID == "" {
		return nil
	}
	var d capsession.TurnEndData
	_ = json.Unmarshal(out.Data, &d)
	// Inspect structured reasons, never the final assistant message.
	reason := d.StopReason
	if failed {
		var payload struct {
			Error string
			Code  string
		}
		_ = json.Unmarshal(out.Data, &payload)
		reason += " " + payload.Code + " " + payload.Error
	}
	failed = failed || d.Failed
	msg := strings.NewReplacer("_", " ", "-", " ").Replace(strings.ToLower(reason))
	// ACP policy refusals require intervention, not transport retries.
	permanent := failed && policyRefusal(reason)
	for _, key := range []string{"unauthorized", "forbidden", "invalid api key", "permission denied", "authentication failed", "unauthenticated", "http 401", "http 403"} {
		if strings.Contains(msg, key) {
			permanent = failed
			break
		}
	}
	p.endMu.Lock()
	defer p.endMu.Unlock()
	end := turnEnd{at: p.now(), shutdown: d.StopReason == "shutdown", confirmed: out.Type == agentkit.EventTurnEnd, permanent: permanent, channel: target.ChannelID, cancelled: d.Cancelled, failed: failed}
	p.ended = append(p.ended, end)
	if p.lastWrite == "" {
		return nil
	}
	var page journalPage
	if err := json.Unmarshal([]byte(p.lastWrite), &page); err != nil {
		return err
	}
	p.finishSnapshot(&page, end)
	return p.savePage(page)
}

// taskOf accepts a raw task ID or a host-prefixed channel (AgentDock).
func taskOf[T any](tasks map[string]T, channel string) string {
	if _, ok := tasks[channel]; ok {
		return channel
	}
	for id := range tasks {
		if strings.HasSuffix(channel, "-"+id) || strings.HasSuffix(channel, ":"+id) {
			return id
		}
	}
	return ""
}

func (p *Platform) queuedFor(id string) bool {
	for _, q := range p.queue {
		if q.task == id {
			return true
		}
	}
	return false
}

// Some ACP bridges prefix the JSON-RPC error with the method name.
// Only inspect the error code, not words in the human-readable message.
func policyRefusal(reason string) bool {
	if strings.EqualFold(strings.TrimSpace(reason), "cyberPolicy") {
		return true
	}
	start := strings.IndexByte(reason, '{')
	if start < 0 {
		return false
	}
	var rpc struct {
		Data struct{ CodexErrorInfo string }
	}
	return json.NewDecoder(strings.NewReader(reason[start:])).Decode(&rpc) == nil && strings.EqualFold(rpc.Data.CodexErrorInfo, "cyberPolicy")
}
