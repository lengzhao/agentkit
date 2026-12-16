package taskloom

import (
	"encoding/json"

	"strings"

	"github.com/lengzhao/agentkit"
	capsession "github.com/lengzhao/agentkit/cap/session"
	"github.com/lengzhao/agentkit/runtime/rctx"
)

// Events arrive concurrently; only Receive mutates the journal.
// turnEnd is one EventTurnEnd as Send saw it.
type turnEnd struct {
	channel                      string
	confirmed                    bool
	cancelled, failed, permanent bool
}

// turnEnded runs on a runner goroutine: it only records the end for Receive.
func (p *Platform) turnEnded(out agentkit.OutboundEvent, failed bool) {
	target, ok := rctx.RouteTargetFromRoute(out.Route)
	if !ok || target.ChannelID == "" {
		return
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
	permanent := false
	for _, key := range []string{"unauthorized", "forbidden", "invalid api key", "permission denied", "authentication failed", "unauthenticated", "http 401", "http 403"} {
		if strings.Contains(msg, key) {
			permanent = failed
			break
		}
	}
	p.endMu.Lock()
	p.ended = append(p.ended, turnEnd{confirmed: out.Type == agentkit.EventTurnEnd, permanent: permanent, channel: target.ChannelID, cancelled: d.Cancelled, failed: failed})
	p.endMu.Unlock()
}

// taskOf maps a turn's channel to a task this process woke. The channel is the
// task ID as event set it; a host that namespaces conversations may prefix it
// ("<scope>-<task>"), so a known task ID at the end also matches.
func (p *Platform) taskOf(channel string) string {
	if _, ok := p.tasks[channel]; ok {
		return channel
	}
	for id := range p.tasks {
		if strings.HasSuffix(channel, "-"+id) || strings.HasSuffix(channel, ":"+id) {
			return id
		}
	}
	return ""
}

// wakeDue wakes the due tasks that still wait on the Agent, with one inbox read.
func (p *Platform) queuedFor(id string) bool {
	for _, q := range p.queue {
		if q.task == id {
			return true
		}
	}
	return false
}
