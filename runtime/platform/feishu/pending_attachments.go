package feishu

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/lengzhao/agentkit"
	capsession "github.com/lengzhao/agentkit/cap/session"
	"github.com/lengzhao/agentkit/runtime/platform/common"
	"github.com/lengzhao/agentkit/runtime/rctx"
	"github.com/lengzhao/agentkit/runtime/session/sessctx"
)

// defaultPendingAttachTTL is how long a buffered attachment waits for a
// follow-up text message before being silently dropped. Feishu sends files
// and text as separate messages; the buffer bridges "file first, text later"
// into a single user turn. Three minutes covers the typical typing gap while
// keeping memory bounded.
const defaultPendingAttachTTL = 3 * time.Minute

// bufferAttachment keeps an already-saved reference pinned to its ingress cwd.
// An empty user key preserves the legacy per-delivery pairing policy.
func (p *Platform) bufferAttachment(sessionKey string, att common.PresavedAttachment) {
	p.attachmentMu.Lock()
	defer p.attachmentMu.Unlock()
	key := attachmentKey{Session: sessionKey}
	entry := p.attachmentEntryLocked(key, replyContext{}, "")
	entry.attachments = append(entry.attachments, att)
	p.resetAttachmentTimerLocked(key, entry)
}

// pendingAttachTTL returns the configured TTL, falling back to the default.
func (p *Platform) pendingAttachTTL() time.Duration {
	if p.pendingTTL > 0 {
		return p.pendingTTL
	}
	return defaultPendingAttachTTL
}

// saveAndBuffer downloads-then-saves are done by the caller; this helper takes
// already-downloaded bytes, persists them to upload/, and buffers the result.
func (p *Platform) saveAndBuffer(sessionKey string, data []byte, mimeType, fileName string) {
	route := rctx.SessionRoute(p.platformTag, sessionKey).WithInstance(p.PlatformInstance())
	policy := rctx.RoutePolicyForPlatform(p.platformTag, rctx.DefaultRoutePolicy(p.sessionScope))
	env := rctx.ResolveEnvelope(agentkit.MessageEvent{Envelope: agentkit.TurnEnvelope{Route: route}}, policy)
	ctx := rctx.ApplyEnvelopeToContext(context.Background(), env)
	entry := rctx.ActiveEntryKey(route, policy, env.Actor.UserID)
	owner, err := capsession.ResolveActiveSessionID(ctx, p.sessionStore, entry)
	if err != nil {
		slog.Warn(p.tag()+": resolve buffered attachment owner failed", "error", err)
		return
	}
	env.Conversation = string(owner)
	ctx = rctx.ApplyEnvelopeToContext(ctx, env)
	if p.sessionStore != nil {
		snapshot, resolveErr := sessctx.Resolve(ctx, p.sessionStore, p.workspace)
		if resolveErr != nil {
			slog.Warn(p.tag()+": resolve buffered attachment directory failed", "error", resolveErr)
			return
		}
		ctx = rctx.WithSessionContext(ctx, snapshot)
		if snapshot.Cwd != "" {
			if err = os.MkdirAll(snapshot.Cwd, 0755); err != nil {
				slog.Warn(p.tag()+": create buffered attachment directory failed", "error", err)
				return
			}
		}
	}
	saved, err := common.SaveInboundAttachmentsAt(ctx, p.workspace, []common.FileAttachment{{MimeType: mimeType, Data: data, FileName: fileName}})
	if err != nil || len(saved) == 0 {
		slog.Warn(p.tag()+": save buffered attachment failed", "error", err)
		return
	}
	if p.sessionStore == nil {
		saved[0].Owner.Unknown = true
	}
	p.bufferAttachment(sessionKey, saved[0])
}

// isAttachmentMsgType reports whether a Feishu message type carries only an
// attachment payload (no free-form text). These are admitted into an
// already-engaged thread without an explicit @bot mention.
func isAttachmentMsgType(msgType string) bool {
	switch msgType {
	case "image", "file", "audio", "media", "sticker":
		return true
	}
	return false
}

// markThreadSessionActive records that a thread sessionKey has been engaged
// by an @bot message, enabling attachment-only follow-ups inside the thread.
// No-op when thread isolation is disabled or sessionKey is not a thread key.
func (p *Platform) markThreadSessionActive(sessionKey string) {
	if !p.threadIsolation || !isThreadSessionKey(sessionKey) {
		return
	}
	p.activeThreadSessions.Store(sessionKey, time.Now())
}

// isActiveThreadSession reports whether the given sessionKey corresponds to a
// thread that has previously been engaged by an @bot message.
func (p *Platform) isActiveThreadSession(sessionKey string) bool {
	if !p.threadIsolation || !isThreadSessionKey(sessionKey) {
		return false
	}
	_, ok := p.activeThreadSessions.Load(sessionKey)
	return ok
}

// allowsUnmentionedGroupMessage reports whether a group message that does not
// @ the bot should still be dispatched. Only bot-engaged topic threads
// (threadIsolation) qualify: with threadNoMention every follow-up message in
// the thread passes; by default only attachment-only messages are admitted.
func (p *Platform) allowsUnmentionedGroupMessage(msgType, sessionKey string) bool {
	if !p.threadIsolation || !p.isActiveThreadSession(sessionKey) {
		return false
	}
	if p.threadNoMention {
		return true
	}
	return isAttachmentMsgType(msgType)
}
