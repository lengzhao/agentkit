package feishu

import (
	"context"
	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/cap/workspace"
	"github.com/lengzhao/agentkit/runtime/rctx"
	"github.com/lengzhao/agentkit/runtime/session/sessstore"
	rtworkspace "github.com/lengzhao/agentkit/runtime/workspace"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lengzhao/agentkit/runtime/platform/common"
)

func TestBufferAndDrainPendingAttachments(t *testing.T) {
	p := &Platform{}
	const key = "feishu:oc_chat:ou_user"

	// Buffer two attachments.
	p.bufferAttachment(key, common.PresavedAttachment{Path: "upload/a.pdf", Mime: "application/pdf", Size: 100, OrigName: "a.pdf"})
	p.bufferAttachment(key, common.PresavedAttachment{Path: "upload/b.png", Mime: "image/png", Size: 200, OrigName: "b.png", Image: true})

	atts := p.drainPendingAttachments(key)
	if len(atts) != 2 {
		t.Fatalf("drained = %d attachments, want 2", len(atts))
	}
	if atts[0].Path != "upload/a.pdf" || atts[1].Path != "upload/b.png" {
		t.Fatalf("paths = %q, %q", atts[0].Path, atts[1].Path)
	}
	if !atts[1].Image {
		t.Fatal("second attachment should be image")
	}

	// Drain again returns nil (entry removed).
	if got := p.drainPendingAttachments(key); got != nil {
		t.Fatalf("second drain = %v, want nil", got)
	}
}

func TestDrainPendingAttachmentsEmpty(t *testing.T) {
	p := &Platform{}
	if got := p.drainPendingAttachments("nope"); got != nil {
		t.Fatalf("drain on missing key = %v, want nil", got)
	}
}

func TestExpirePendingAttachments(t *testing.T) {
	p := &Platform{pendingTTL: 50 * time.Millisecond}
	const key = "feishu:oc_chat:ou_user"

	p.bufferAttachment(key, common.PresavedAttachment{Path: "upload/a.pdf"})
	// Wait for the TTL timer to fire.
	time.Sleep(150 * time.Millisecond)

	if got := p.drainPendingAttachments(key); got != nil {
		t.Fatalf("drain after expiry = %v, want nil", got)
	}
}

func TestFlushPendingAttachments(t *testing.T) {
	p := &Platform{pendingTTL: time.Hour}
	p.bufferAttachment("k1", common.PresavedAttachment{Path: "upload/a"})
	p.bufferAttachment("k2", common.PresavedAttachment{Path: "upload/b"})

	p.flushAttachments()

	if got := p.drainPendingAttachments("k1"); got != nil {
		t.Fatalf("drain k1 after flush = %v, want nil", got)
	}
	if got := p.drainPendingAttachments("k2"); got != nil {
		t.Fatalf("drain k2 after flush = %v, want nil", got)
	}
}

func TestBufferAttachmentResetsTimer(t *testing.T) {
	p := &Platform{pendingTTL: 80 * time.Millisecond}
	const key = "feishu:oc_chat:ou_user"

	p.bufferAttachment(key, common.PresavedAttachment{Path: "upload/a"})
	time.Sleep(50 * time.Millisecond)
	// Second buffer should reset the timer so the first one doesn't expire.
	p.bufferAttachment(key, common.PresavedAttachment{Path: "upload/b"})
	time.Sleep(50 * time.Millisecond)

	atts := p.drainPendingAttachments(key)
	if len(atts) != 2 {
		t.Fatalf("drained = %d, want 2 (timer should have been reset)", len(atts))
	}
}

func TestPendingAttachTTLDefault(t *testing.T) {
	p := &Platform{}
	if got := p.pendingAttachTTL(); got != defaultPendingAttachTTL {
		t.Fatalf("default TTL = %v, want %v", got, defaultPendingAttachTTL)
	}
	p.pendingTTL = 42 * time.Second
	if got := p.pendingAttachTTL(); got != 42*time.Second {
		t.Fatalf("configured TTL = %v, want 42s", got)
	}
}

func TestIsAttachmentMsgType(t *testing.T) {
	for _, mt := range []string{"image", "file", "audio", "media", "sticker"} {
		if !isAttachmentMsgType(mt) {
			t.Errorf("isAttachmentMsgType(%q) = false, want true", mt)
		}
	}
	for _, mt := range []string{"text", "post", "merge_forward", ""} {
		if isAttachmentMsgType(mt) {
			t.Errorf("isAttachmentMsgType(%q) = true, want false", mt)
		}
	}
}

func TestMarkAndIsActiveThreadSession(t *testing.T) {
	const threadKey = "feishu:oc_chat:t:om_root:u:ou_user"
	const directKey = "feishu:oc_chat:u:ou_user"

	t.Run("thread isolation disabled is no-op", func(t *testing.T) {
		p := &Platform{threadIsolation: false}
		p.markThreadSessionActive(threadKey)
		if p.isActiveThreadSession(threadKey) {
			t.Fatal("expected no-op when thread_isolation is off")
		}
	})

	t.Run("non-thread sessionKey is ignored", func(t *testing.T) {
		p := &Platform{threadIsolation: true}
		p.markThreadSessionActive(directKey)
		if p.isActiveThreadSession(directKey) {
			t.Fatal("expected non-thread sessionKey to be ignored")
		}
	})

	t.Run("thread sessionKey is recorded", func(t *testing.T) {
		p := &Platform{threadIsolation: true}
		if p.isActiveThreadSession(threadKey) {
			t.Fatal("thread should not be active before mark")
		}
		p.markThreadSessionActive(threadKey)
		if !p.isActiveThreadSession(threadKey) {
			t.Fatal("thread should be active after mark")
		}
	})
}

func TestAllowsUnmentionedGroupMessage(t *testing.T) {
	const threadKey = "feishu:oc_chat:t:om_root:u:ou_user"

	t.Run("default: only attachments pass in engaged thread", func(t *testing.T) {
		p := &Platform{threadIsolation: true}
		p.markThreadSessionActive(threadKey)
		if !p.allowsUnmentionedGroupMessage("image", threadKey) {
			t.Fatal("attachment should pass in engaged thread by default")
		}
		if p.allowsUnmentionedGroupMessage("text", threadKey) {
			t.Fatal("text should require @bot by default")
		}
	})

	t.Run("threadNoMention: every message passes in engaged thread", func(t *testing.T) {
		p := &Platform{threadIsolation: true, threadNoMention: true}
		p.markThreadSessionActive(threadKey)
		for _, mt := range []string{"text", "post", "image", "file"} {
			if !p.allowsUnmentionedGroupMessage(mt, threadKey) {
				t.Fatalf("msg type %q should pass with threadNoMention", mt)
			}
		}
	})

	t.Run("not engaged thread still requires mention", func(t *testing.T) {
		p := &Platform{threadIsolation: true, threadNoMention: true}
		if p.allowsUnmentionedGroupMessage("text", threadKey) {
			t.Fatal("un-engaged thread should still require @bot")
		}
	})

	t.Run("thread isolation disabled never passes", func(t *testing.T) {
		p := &Platform{threadIsolation: false, threadNoMention: true}
		p.markThreadSessionActive(threadKey)
		if p.allowsUnmentionedGroupMessage("text", threadKey) {
			t.Fatal("thread isolation off should require @bot")
		}
	})
}

func TestBufferedAttachmentsKeepAdapterWorkspace(t *testing.T) {
	ws, err := rtworkspace.NewTenant(rtworkspace.TenantConfig{Global: t.TempDir(), LocalBase: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{}
	for _, instance := range []string{"lark", "lark1"} {
		p := &Platform{platformTag: "lark", workspace: ws}
		p.SetPlatformInstance(instance)
		p.saveAndBuffer("lark:C1", []byte(instance), "text/plain", "same.txt")
		opts := common.InboundOptsFor(ws)
		opts.PresavedAttachments = p.drainPendingAttachments("lark:C1")
		p.flushAttachments()
		event := common.InboundFromContent("assistant", p.inboundRoute(inboundMessage{sessionID: "lark:C1"}), "U1", "file", "", nil, nil, nil, nil, opts)
		env := rctx.ResolveEnvelope(event, rctx.DefaultRoutePolicy(agentkit.SessionScopeChannel))
		path, err := rtworkspace.ResolveFile(rctx.ApplyEnvelopeToContext(context.Background(), env), ws, "upload/same.txt")
		if err != nil {
			t.Fatal(err)
		}
		paths[instance] = path
		if !strings.Contains(event.Message.Content[0].Text, path) {
			t.Fatalf("model path missing %q: %s", path, event.Message.Content[0].Text)
		}
	}
	for instance, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != instance {
			t.Fatalf("%s content=%q", instance, data)
		}
	}
}

func TestBufferPinsSessionAndCwdBeforeSessionSwitch(t *testing.T) {
	ws := rtworkspace.Static(t.TempDir())
	mem, _ := sessstore.NewMemory(sessstore.MemoryConfig{ID: "lark:C1"})
	store := sessstore.NewStaticStore(mem)
	first, second := t.TempDir(), t.TempDir()
	route := rctx.BuildSessionRoute(agentkit.SessionRouteInput{Platform: "lark", ChannelID: "C1"})
	env := rctx.ResolveEnvelope(agentkit.MessageEvent{Envelope: agentkit.TurnEnvelope{Route: route}}, rctx.DefaultRoutePolicy(agentkit.SessionScopeChannel))
	ctx := rctx.ApplyEnvelopeToContext(context.Background(), env)
	if err := store.SetCwdBind(ctx, "lark:C1", first); err != nil {
		t.Fatal(err)
	}
	p := &Platform{platformTag: "lark", workspace: ws, sessionStore: store, sessionScope: agentkit.SessionScopeChannel}
	p.saveAndBuffer("lark:C1", []byte("buffer"), "text/plain", "a.txt")
	defer p.flushAttachments()
	saved := p.drainPendingAttachments("lark:C1")
	if len(saved) != 1 || saved[0].Path != filepath.Join(first, "upload", "a.txt") || saved[0].Owner.Conversation != "lark:C1" {
		t.Fatalf("buffer = %#v", saved)
	}
	if err := store.SetCwdBind(ctx, "lark:C1", second); err != nil {
		t.Fatal(err)
	}
	opts := common.DeferredInboundOptsFor(ws)
	opts.PresavedAttachments = saved
	event := common.InboundFromContent("assistant", agentkit.SessionRouteInput{Platform: "lark", ChannelID: "C1"}, "", "read", "", nil, nil, nil, nil, opts)
	got, err := common.PrepareInboundAttachments(workspace.WithWorkingDirectory(ctx, second), ws, event)
	if err != nil || got.Attachments[0].Path != saved[0].Path {
		t.Fatalf("buffer moved after cwd change: %v", err)
	}
	env.Conversation = "new-session"
	switched := rctx.ApplyEnvelopeToContext(context.Background(), env)
	if _, err = common.PrepareInboundAttachments(switched, ws, event); err == nil {
		t.Fatal("buffer handed to new session")
	}
}

type bufferSlashCommands struct{}

func (bufferSlashCommands) Dispatch(context.Context, string, string) (string, error) { return "", nil }
func (bufferSlashCommands) List(context.Context) []agentkit.Command                  { return nil }
func TestHandledSlashDoesNotDiscardBufferedAttachments(t *testing.T) {
	p := &Platform{platformTag: "lark", commands: bufferSlashCommands{}, inbox: common.NewInbox(1)}
	defer p.flushAttachments()
	p.dispatchInbound(context.Background(), inboundMessage{sessionID: "lark:C1", content: "/new", presaved: []common.PresavedAttachment{{Path: "/original/a.txt"}}})
	if got := p.drainPendingAttachments("lark:C1"); len(got) != 1 || got[0].Path != "/original/a.txt" {
		t.Fatalf("slash discarded original attachment: %v", got)
	}
}

func (p *Platform) drainPendingAttachments(session string) []common.PresavedAttachment {
	p.attachmentMu.Lock()
	defer p.attachmentMu.Unlock()
	key := attachmentKey{Session: session}
	entry := p.attachments[key]
	if entry == nil {
		return nil
	}
	saved := entry.attachments
	p.removeAttachmentLocked(key, entry)
	return saved
}
