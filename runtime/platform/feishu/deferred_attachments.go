package feishu

import (
	"context"
	"fmt"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/runtime/platform/common"
)

func (p *Platform) deferAttachment(ctx context.Context, rc replyContext, user string, owner agentkit.SessionID, data []byte, mime, name string) error {
	if len(data) == 0 {
		return fmt.Errorf("cannot buffer an empty attachment")
	}
	staged, err := common.StageInboundUploads(agentkit.MessageEvent{Uploads: []agentkit.InboundUpload{{Data: data, MIME: mime, OrigName: name, ContentIndex: -1}}})
	if err != nil {
		return err
	}
	key := attachmentKey{rc.sessionKey, user}
	p.attachmentMu.Lock()
	entry := p.attachments[key]
	if entry != nil && entry.owner != owner {
		p.attachmentMu.Unlock()
		common.ReleaseInboundUploads(staged)
		return fmt.Errorf("pending files belong to another logical session")
	}
	first := entry == nil
	if first {
		entry = p.attachmentEntryLocked(key, rc, owner)
	}
	for _, u := range staged.Uploads {
		u.Source = newRetainedUpload(u.Source)
		entry.uploads = append(entry.uploads, u)
	}
	p.resetAttachmentTimerLocked(key, entry)
	p.attachmentMu.Unlock()
	if first && p.client != nil {
		notice := "文件已收到，请继续说明需要我做什么。"
		if p.cfg.DMThreadMode && rc.chatType == "p2p" {
			notice = "文件已收到，请在此话题说明需要我做什么。"
		}
		if err := p.sendIMContent(ctx, rc, notice); err != nil {
			return fmt.Errorf("file buffered but receipt failed: %w", err)
		}
	}
	return nil
}

// deferredRoute never changes ownership. A unique top-level DM continuation is
// routed back to the original topic, rather than moving files into a new topic.
func (p *Platform) deferredRoute(rc replyContext, user string, topLevel bool) (replyContext, bool, bool) {
	p.attachmentMu.Lock()
	defer p.attachmentMu.Unlock()
	if entry := p.attachments[attachmentKey{rc.sessionKey, user}]; entry != nil {
		return rc, true, false
	}
	if !topLevel || rc.chatType != "p2p" {
		return rc, false, false
	}
	var candidate *attachmentEntry
	for key, entry := range p.attachments {
		if key.User != user || entry.route.chatID != rc.chatID || entry.route.chatType != "p2p" {
			continue
		}
		if candidate != nil {
			return rc, false, true
		}
		candidate = entry
	}
	if candidate == nil {
		return rc, false, false
	}
	target := candidate.route
	return target, true, false
}

func (p *Platform) consumeDeferred(msg *inboundMessage, owner agentkit.SessionID) error {
	key := attachmentKey{msg.rctx.sessionKey, msg.userID}
	p.attachmentMu.Lock()
	defer p.attachmentMu.Unlock()
	entry := p.attachments[key]
	if entry == nil {
		return nil
	}
	if owner == "" || entry.owner == "" || entry.owner != owner {
		return fmt.Errorf("pending files belong to a previous session; resend them in the intended session")
	}
	msg.deferredEntry = entry
	msg.deferredCount = len(entry.uploads)
	msg.deferredOffset = entry.uploadOffset
	for _, u := range entry.uploads {
		u.Source = u.Source.(*retainedUpload).retain()
		msg.uploads = append(msg.uploads, u)
	}

	return nil
}

// commitDeferred releases pending input only after the runner queue accepted it.
func (p *Platform) commitDeferred(msg inboundMessage, owner agentkit.SessionID) {
	p.attachmentMu.Lock()
	defer p.attachmentMu.Unlock()
	key := attachmentKey{msg.rctx.sessionKey, msg.userID}
	entry := p.attachments[key]
	if entry == nil || entry != msg.deferredEntry || entry.owner != owner || entry.uploadOffset != msg.deferredOffset {
		return
	}
	common.ReleaseInboundUploads(agentkit.MessageEvent{Uploads: entry.uploads[:msg.deferredCount]})
	entry.uploads = entry.uploads[msg.deferredCount:]
	entry.uploadOffset += uint64(msg.deferredCount)
	if len(entry.uploads) == 0 && len(entry.attachments) == 0 {
		p.removeAttachmentLocked(key, entry)
	}
}

// A verified logical-session change retires old pending input instead of blocking
// new messages until its TTL. Unknown ownership is never guessed.
func (p *Platform) pruneDeferredAttachments(ctx context.Context, rc replyContext, user string) {
	if p.sessionStore == nil {
		return
	}
	p.attachmentMu.Lock()
	candidates := make(map[attachmentKey]*attachmentEntry)
	for key, entry := range p.attachments {
		if key.User == user && entry.route.chatID == rc.chatID {
			candidates[key] = entry
		}
	}
	p.attachmentMu.Unlock()
	for key, entry := range candidates {
		env, _, err := p.ingressEnvelope(ctx, entry.route, user)
		if err != nil || env.Conversation == "" || entry.owner == "" || env.Conversation == string(entry.owner) {
			continue
		}
		p.attachmentMu.Lock()
		if p.attachments[key] == entry {
			p.removeAttachmentLocked(key, entry)
		}
		p.attachmentMu.Unlock()
	}
}
