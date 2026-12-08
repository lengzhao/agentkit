package feishu

import (
	"context"
	"testing"
	"time"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/cap/ingress"
	caplarkevent "github.com/lengzhao/agentkit/cap/larkevent"
	"github.com/lengzhao/agentkit/runtime/platform/common"
	"github.com/lengzhao/agentkit/runtime/rctx"
)

func TestBusinessEventsKeepSeparateConversationsAndWorkspaces(t *testing.T) {
	p := &Platform{platformTag: "lark", inbox: common.NewInbox(2), cfg: Config{EventRoutes: map[string]common.EventRoute{"changed": {}}}}
	p.userProfileCache.Store("userA", feishuUserProfileEntry{})
	p.userProfileCache.Store("userB", feishuUserProfileEntry{})
	conversations := map[agentkit.SessionScope][]string{}
	workspaces := map[agentkit.SessionScope][]string{}
	for _, e := range []caplarkevent.Event{{Type: "changed", EventID: "eventA", ChatID: "chatA", UserID: "userA"}, {Type: "changed", EventID: "eventB", ChatID: "chatB", UserID: "userB"}} {
		if err := p.forwardEventToAgent(context.Background(), customEvent{Event: e}); err != nil {
			t.Fatal(err)
		}
		event, _ := p.inbox.Receive(context.Background())
		for _, scope := range []agentkit.SessionScope{agentkit.SessionScopeChannel, agentkit.SessionScopeThread, agentkit.SessionScopeUser} {
			env := rctx.ResolveEnvelope(event, rctx.DefaultRoutePolicy(scope))
			conversations[scope] = append(conversations[scope], env.Conversation)
			workspaces[scope] = append(workspaces[scope], env.Workspace)
		}
	}
	for scope, ids := range conversations {
		if ids[0] == ids[1] || workspaces[scope][0] == workspaces[scope][1] {
			t.Fatalf("scope %s shares state: conversations=%q workspaces=%q", scope, ids, workspaces[scope])
		}
	}
}

func TestShutdownReleasesUnconsumedInboxUpload(t *testing.T) {
	p := &Platform{platformTag: "lark", inbox: common.NewInbox(1)}
	p.inboundPolicy = testIngressPolicy(func(context.Context, ingress.Input) (ingress.Decision, error) { return ingress.Decision{}, nil })
	p.userProfileCache.Store("u", feishuUserProfileEntry{})
	rc := replyContext{chatID: "c", chatType: "p2p", sessionKey: "lark:c:u:u"}
	owner, _ := p.ingressContext(context.Background(), rc, "u")
	if err := p.deferAttachment(context.Background(), rc, "u", owner, []byte("payload"), "text/plain", "a.txt"); err != nil {
		t.Fatal(err)
	}
	source := p.attachments[attachmentKey{rc.sessionKey, "u"}].uploads[0].Source
	defer source.(*retainedUpload).ref.source.Close()
	if err := p.dispatchInbound(context.Background(), inboundMessage{sessionID: agentkit.SessionID(rc.sessionKey), userID: "u", content: "read", rctx: rc}); err != nil {
		t.Fatal(err)
	}
	p.stopRuntime()
	r, err := source.Open()
	if err == nil {
		r.Close()
		t.Fatal("staged file still exists after platform shutdown with unconsumed inbox event")
	}
}

func TestPermissionCallbackStopsWithPlatform(t *testing.T) {
	p := &Platform{platformTag: "lark", inbox: common.NewInbox(1)}
	p.inbox.Push(context.Background(), agentkit.MessageEvent{})
	ev := testCardEvent("perm:allow")
	ev.Event.Action.Value["request_id"] = "review-request"
	done := make(chan struct{})
	go func() { defer close(done); p.onCardAction(ev) }()
	defer func() { p.inbox.Receive(context.Background()); <-done }()
	p.stopRuntime()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("permission SDK callback remains blocked on full inbox after shutdown")
	}
}
