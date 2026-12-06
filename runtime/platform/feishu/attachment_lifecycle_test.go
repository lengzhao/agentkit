package feishu

import (
	"context"
	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/cap/ingress"
	"github.com/lengzhao/agentkit/runtime/platform/common"
	"io"
	"testing"
	"time"
)

func TestSavedAttachmentsSurviveRejectedQueue(t *testing.T) {
	p := &Platform{platformTag: "lark", inbox: common.NewInbox(1)}
	defer p.flushAttachments()
	p.userProfileCache.Store("u", feishuUserProfileEntry{})
	p.chatNameCache.Store("c", "Chat")
	p.bufferAttachment("lark:c:u:u", common.PresavedAttachment{Path: "/original/a.txt", OrigName: "a.txt"})
	p.inbox.Push(context.Background(), agentkit.MessageEvent{})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	rc := replyContext{chatID: "c", chatType: "p2p", sessionKey: "lark:c:u:u"}
	p.dispatchMessageContent(ctx, "text", `{"text":"read"}`, nil, "m", rc.sessionKey, "u", "c", rc, "")
	if got := p.drainPendingAttachments(rc.sessionKey); len(got) != 1 || got[0].Path != "/original/a.txt" {
		t.Fatalf("queue rejection lost attachment: %+v", got)
	}
}

func TestDeferredQueueTransfersStagedSource(t *testing.T) {
	p := &Platform{platformTag: "lark", inbox: common.NewInbox(1)}
	p.inboundPolicy = testIngressPolicy(func(context.Context, ingress.Input) (ingress.Decision, error) { return ingress.Decision{}, nil })
	p.userProfileCache.Store("u", feishuUserProfileEntry{})
	rc := replyContext{chatID: "c", chatType: "p2p", sessionKey: "lark:c:u:u"}
	owner, _ := p.ingressContext(context.Background(), rc, "u")
	if err := p.deferAttachment(context.Background(), rc, "u", owner, []byte("payload"), "image/png", "a.png"); err != nil {
		t.Fatal(err)
	}
	defer p.flushAttachments()
	p.dispatchInbound(context.Background(), inboundMessage{sessionID: agentkit.SessionID(rc.sessionKey), userID: "u", content: "read", rctx: rc})
	event, err := p.inbox.Receive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer common.ReleaseInboundUploads(event)
	if len(event.Uploads) != 1 || event.Uploads[0].Source == nil || len(event.Uploads[0].Data) != 0 {
		t.Fatalf("staging was expanded back into bytes: %+v", event.Uploads)
	}
	index := event.Uploads[0].ContentIndex
	if index < 0 || event.Message.Content[index].Type != "image_url" {
		t.Fatal("lost image content reference")
	}
	// Buffer shutdown must not invalidate the accepted queue's ownership.
	p.flushAttachments()
	reader, err := event.Uploads[0].Source.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil || string(data) != "payload" {
		t.Fatalf("data=%q err=%v", data, err)
	}
}

func TestDeferredCommitDoesNotConsumeLaterUpload(t *testing.T) {
	p := &Platform{}
	defer p.flushAttachments()
	rc := replyContext{sessionKey: "route"}
	if err := p.deferAttachment(context.Background(), rc, "u", "owner", []byte("first"), "text/plain", "first"); err != nil {
		t.Fatal(err)
	}
	msg := inboundMessage{userID: "u", rctx: rc}
	if err := p.consumeDeferred(&msg, "owner"); err != nil {
		t.Fatal(err)
	}
	defer common.ReleaseInboundUploads(agentkit.MessageEvent{Uploads: msg.uploads})
	if err := p.deferAttachment(context.Background(), rc, "u", "owner", []byte("second"), "text/plain", "second"); err != nil {
		t.Fatal(err)
	}
	p.commitDeferred(msg, "owner")
	next := inboundMessage{userID: "u", rctx: rc}
	if err := p.consumeDeferred(&next, "owner"); err != nil {
		t.Fatal(err)
	}
	assertBufferedUpload(t, next, "second")
}

func TestDeferredRejectedQueueKeepsStagedSource(t *testing.T) {
	p := &Platform{platformTag: "lark", inbox: common.NewInbox(1)}
	defer p.flushAttachments()
	p.inboundPolicy = testIngressPolicy(func(context.Context, ingress.Input) (ingress.Decision, error) { return ingress.Decision{}, nil })
	p.userProfileCache.Store("u", feishuUserProfileEntry{})
	rc := replyContext{chatID: "c", chatType: "p2p", sessionKey: "lark:c:u:u"}
	owner, _ := p.ingressContext(context.Background(), rc, "u")
	p.deferAttachment(context.Background(), rc, "u", owner, []byte("payload"), "text/plain", "a.txt")
	p.inbox.Push(context.Background(), agentkit.MessageEvent{})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	msg := inboundMessage{sessionID: agentkit.SessionID(rc.sessionKey), userID: "u", content: "read", rctx: rc}
	p.dispatchInbound(ctx, msg)
	p.inbox.Receive(context.Background()) // remove the blocking event
	p.dispatchInbound(context.Background(), msg)
	event, err := p.inbox.Receive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer common.ReleaseInboundUploads(event)
	if len(event.Uploads) != 1 || event.Uploads[0].Source == nil {
		t.Fatalf("retry lost staged upload: %+v", event.Uploads)
	}
	reader, err := event.Uploads[0].Source.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil || string(data) != "payload" {
		t.Fatalf("retry data=%q err=%v", data, err)
	}
}

func TestOverlappingDeferredCommitDoesNotConsumeNewInput(t *testing.T) {
	p := &Platform{}
	defer p.flushAttachments()
	rc := replyContext{sessionKey: "route"}
	p.deferAttachment(context.Background(), rc, "u", "owner", []byte("first"), "text/plain", "first")
	first, overlap := inboundMessage{userID: "u", rctx: rc}, inboundMessage{userID: "u", rctx: rc}
	p.consumeDeferred(&first, "owner")
	p.consumeDeferred(&overlap, "owner")
	defer common.ReleaseInboundUploads(agentkit.MessageEvent{Uploads: first.uploads})
	defer common.ReleaseInboundUploads(agentkit.MessageEvent{Uploads: overlap.uploads})
	p.deferAttachment(context.Background(), rc, "u", "owner", []byte("second"), "text/plain", "second")
	p.commitDeferred(first, "owner")
	p.commitDeferred(overlap, "owner")
	next := inboundMessage{userID: "u", rctx: rc}
	p.consumeDeferred(&next, "owner")
	assertBufferedUpload(t, next, "second")
}
