package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	"net/http"
	"strings"
	"testing"
	"time"

	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	"github.com/lengzhao/agentkit"
	caplarkevent "github.com/lengzhao/agentkit/cap/larkevent"
	"github.com/lengzhao/agentkit/runtime/platform/common"
)

// recordingHandler 记录收到的事件 event_id。
type recordingHandler struct {
	eventTypes []string
	handled    chan string
}

func (h *recordingHandler) EventTypes() []string { return h.eventTypes }

func (h *recordingHandler) Handle(_ context.Context, event caplarkevent.Event) error {
	if h.handled != nil {
		h.handled <- event.EventID
	}
	return nil
}

func TestParseCustomEvent(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		wantID    string
		wantType  string
		wantChat  string
		wantUser  string
		wantHasTs bool
	}{
		{
			name: "chat and sender",
			body: `{
				"schema":"2.0",
				"header":{"event_id":"e1","event_type":"im.chat.member.user.added_v1","create_time":"1700000000000"},
				"event":{"chat_id":"oc_1","sender":{"sender_id":{"open_id":"ou_1"}}}
			}`,
			wantID:    "e1",
			wantType:  "im.chat.member.user.added_v1",
			wantChat:  "oc_1",
			wantUser:  "ou_1",
			wantHasTs: true,
		},
		{
			name: "message chat_id and operator",
			body: `{
				"header":{"event_id":"e2","event_type":"im.chat.updated_v1"},
				"event":{"message":{"chat_id":"oc_2"},"operator":{"operator_id":{"open_id":"ou_2"}}}
			}`,
			wantID:   "e2",
			wantType: "im.chat.updated_v1",
			wantChat: "oc_2",
			wantUser: "ou_2",
		},
		{
			name: "no context",
			body: `{
				"header":{"event_id":"e3","event_type":"drive.file.created_v1"},
				"event":{"file_token":"x"}
			}`,
			wantID:   "e3",
			wantType: "drive.file.created_v1",
		},
		{
			name: "subscriber_ids carries user identity",
			body: `{
				"schema":"2.0",
				"header":{"event_id":"e4","event_type":"minutes.minute.generated_v1","create_time":"1792045223366"},
				"event":{"minute_token":"token1","subscriber_ids":[{"open_id":"ou_sub","user_id":"u1"}]}
			}`,
			wantID:    "e4",
			wantType:  "minutes.minute.generated_v1",
			wantUser:  "ou_sub",
			wantHasTs: true,
		},
		{
			name: "empty subscriber_ids falls back to empty user",
			body: `{
				"header":{"event_id":"e5","event_type":"vc.note.generated_v1"},
				"event":{"subscriber_ids":[]}
			}`,
			wantID:   "e5",
			wantType: "vc.note.generated_v1",
		},
		{
			name:     "invalid json falls back to registered type",
			body:     `not-json`,
			wantType: "fallback.type",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			evt := parseCustomEvent("fallback.type", []byte(tt.body))
			if evt.EventID != tt.wantID {
				t.Errorf("EventID = %q, want %q", evt.EventID, tt.wantID)
			}
			if evt.Type != tt.wantType {
				t.Errorf("Type = %q, want %q", evt.Type, tt.wantType)
			}
			if evt.ChatID != tt.wantChat {
				t.Errorf("ChatID = %q, want %q", evt.ChatID, tt.wantChat)
			}
			if evt.UserID != tt.wantUser {
				t.Errorf("UserID = %q, want %q", evt.UserID, tt.wantUser)
			}
			if gotTs := !evt.createTime.IsZero(); gotTs != tt.wantHasTs {
				t.Errorf("createTime set = %v, want %v", gotTs, tt.wantHasTs)
			}
			if string(evt.Raw) != tt.body {
				t.Errorf("Raw should carry the original body")
			}
		})
	}
}

func TestCustomEventRoutes(t *testing.T) {
	h1 := &recordingHandler{eventTypes: []string{"a_v1", "b_v1", "  "}}
	h2 := &recordingHandler{eventTypes: []string{"a_v1"}}
	p := &Platform{
		platformTag:    "lark",
		eventHandlers:  []caplarkevent.Handler{h1, h2},
		forwardToAgent: map[string]bool{"b_v1": true, "c_v1": true},
	}
	routes := p.customEventRoutes()

	if got := len(routes["a_v1"].handlers); got != 2 {
		t.Errorf("a_v1 handlers = %d, want 2", got)
	}
	if routes["a_v1"].toAgent {
		t.Errorf("a_v1 toAgent = true, want false")
	}
	if got := len(routes["b_v1"].handlers); got != 1 || !routes["b_v1"].toAgent {
		t.Errorf("b_v1 = handlers %d toAgent %v, want 1 + true", got, routes["b_v1"].toAgent)
	}
	if got := len(routes["c_v1"].handlers); got != 0 || !routes["c_v1"].toAgent {
		t.Errorf("c_v1 = handlers %d toAgent %v, want 0 + true", got, routes["c_v1"].toAgent)
	}
	if _, ok := routes[""]; ok {
		t.Errorf("blank event type must be skipped")
	}
}

func TestDispatchCustomEventDedup(t *testing.T) {
	h := &recordingHandler{eventTypes: []string{"a_v1"}, handled: make(chan string, 2)}
	p := &Platform{
		platformTag: "lark",
		inbox:       common.NewInbox(4),
		dedup:       &common.MessageDedup{},
	}
	route := &customEventRoute{handlers: []caplarkevent.Handler{h}}
	body := []byte(`{"header":{"event_id":"dup-1","event_type":"a_v1"},"event":{}}`)
	req := &larkevent.EventReq{Body: body}

	p.dispatchCustomEvent("a_v1", route, req)
	p.dispatchCustomEvent("a_v1", route, req) // 同 event_id，应被去重

	select {
	case id := <-h.handled:
		if id != "dup-1" {
			t.Fatalf("handled event_id = %q, want dup-1", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler was not called")
	}
	select {
	case <-h.handled:
		t.Fatal("duplicate event reached handler")
	case <-time.After(200 * time.Millisecond):
	}
}

// 重启前的旧事件（飞书重推补送）不应被进程启动时间过滤丢弃——
// 停机期间的事件正是靠重推送达，重复投递由 event_id 去重兜底。
func TestDispatchCustomEventAcceptsPreStartEvent(t *testing.T) {
	h := &recordingHandler{eventTypes: []string{"a_v1"}, handled: make(chan string, 1)}
	p := &Platform{
		platformTag: "lark",
		inbox:       common.NewInbox(4),
		dedup:       &common.MessageDedup{},
	}
	route := &customEventRoute{handlers: []caplarkevent.Handler{h}}
	// create_time 为 1 小时前，远早于进程启动时间
	body := []byte(`{"header":{"event_id":"old-1","event_type":"a_v1","create_time":"1700000000000"},"event":{}}`)
	p.dispatchCustomEvent("a_v1", route, &larkevent.EventReq{Body: body})

	select {
	case id := <-h.handled:
		if id != "old-1" {
			t.Fatalf("handled event_id = %q, want old-1", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pre-start event was dropped; retries after downtime must be accepted")
	}
}

func TestForwardEventToAgentRouting(t *testing.T) {
	tests := []struct {
		name         string
		chatID       string
		userID       string
		wantSession  string
		wantRcChat   string
		wantChatType string
	}{
		{name: "group context", chatID: "oc_1", userID: "ou_1", wantSession: "lark:evt-6531:u:ou_1", wantRcChat: "oc_1", wantChatType: "group"},
		{name: "user only", userID: "ou_1", wantSession: "lark:evt-6531:u:ou_1", wantRcChat: "ou_1", wantChatType: "p2p"},
		{name: "no context", wantSession: "lark:evt-6531", wantRcChat: "", wantChatType: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &Platform{
				platformTag: "lark",
				inbox:       common.NewInbox(4),
				dedup:       &common.MessageDedup{},
			}
			raw, _ := json.Marshal(map[string]any{"event_type": "x_v1"})
			p.forwardEventToAgent(context.Background(), customEvent{
				Event: caplarkevent.Event{Type: "x_v1", EventID: "e1", ChatID: tt.chatID, UserID: tt.userID, Raw: raw},
			})

			rc, ok := p.deliveryFor(agentkit.SessionID(tt.wantSession))
			if !ok {
				t.Fatalf("no delivery stored for session %q", tt.wantSession)
			}
			if rc.chatID != tt.wantRcChat {
				t.Errorf("reply chatID = %q, want %q", rc.chatID, tt.wantRcChat)
			}
			if rc.chatType != tt.wantChatType {
				t.Errorf("reply chatType = %q, want %q", rc.chatType, tt.wantChatType)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			event, err := p.inbox.Receive(ctx)
			if err != nil {
				t.Fatalf("inbox receive: %v", err)
			}
			text := assistantText(event.Message)
			if !strings.Contains(text, "[事件] x_v1") {
				t.Errorf("inbound content = %q, want [事件] x_v1 prefix", text)
			}
		})
	}
}

func TestForwardEventSessionKeyIsolatedPerEvent(t *testing.T) {
	a := forwardEventSessionKey("lark", customEvent{Event: caplarkevent.Event{EventID: "e1", UserID: "ou_1"}})
	b := forwardEventSessionKey("lark", customEvent{Event: caplarkevent.Event{EventID: "e2", UserID: "ou_1"}})
	if a == b {
		t.Fatalf("same user should get distinct sessions: %q", a)
	}
	if a != "lark:evt-6531:u:ou_1" || b != "lark:evt-6532:u:ou_1" {
		t.Fatalf("sessions = %q and %q", a, b)
	}
}

func TestReceiveIDType(t *testing.T) {
	if got := receiveIDType("ou_abc"); got != "open_id" {
		t.Errorf("receiveIDType(ou_abc) = %q, want open_id", got)
	}
	if got := receiveIDType("oc_abc"); got != "chat_id" {
		t.Errorf("receiveIDType(oc_abc) = %q, want chat_id", got)
	}
}

func TestForwardEventDMThread(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			creates, replies := 0, 0
			p, srv := newCardkitMockPlatform(cardkitMockHandler(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.Contains(r.URL.Path, "/contact/") {
					_, _ = w.Write([]byte(`{"code":0}`))
					return
				}
				if strings.HasSuffix(r.URL.Path, "/reply") {
					replies++
					var body struct {
						ReplyInThread bool `json:"reply_in_thread"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					if !body.ReplyInThread || !strings.Contains(r.URL.Path, "/om_root/") {
						t.Error("reply missing topic anchor")
					}
					_, _ = w.Write([]byte(`{"code":0,"data":{"message_id":"om_reply"}}`))
					return
				}
				creates++
				var request struct {
					MsgType string `json:"msg_type"`
					Content string `json:"content"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				if request.MsgType != "interactive" {
					t.Errorf("event root must be a receipt card, got %q", request.MsgType)
				}
				var card map[string]any
				if err := json.Unmarshal([]byte(request.Content), &card); err != nil {
					t.Errorf("invalid root card: %v", err)
				}
				if strings.Contains(request.Content, "[事件]") {
					t.Errorf("technical event marker leaked into receipt: %s", request.Content)
				}
				if !strings.Contains(request.Content, "收到事件 x_v1，正在处理…") {
					t.Errorf("receipt title missing: %s", request.Content)
				}
				if r.URL.Query().Get("receive_id_type") != "open_id" {
					t.Error("expected open_id delivery")
				}
				if fail {
					_, _ = w.Write([]byte(`{"code":230001,"msg":"denied"}`))
					return
				}
				_, _ = w.Write([]byte(`{"code":0,"data":{"message_id":"om_root","chat_id":"oc_dm"}}`))
			}))
			defer srv.Close()
			p.cfg.DMThreadMode = true
			p.inbox = common.NewInbox(4)
			p.forwardEventToAgent(context.Background(), customEvent{Event: caplarkevent.Event{Type: "x_v1", EventID: "e1", UserID: "ou_1", Raw: json.RawMessage(`{}`)}})
			want := "lark:evt-6531:u:ou_1"
			if !fail {
				want = p.makeSessionKey(&larkim.EventMessage{ChatType: eventThreadTestString("p2p"), MessageId: eventThreadTestString("om_followup"), RootId: eventThreadTestString("om_root"), ThreadId: eventThreadTestString("omt_topic")}, "oc_dm", "ou_1")
			}
			rc, ok := p.deliveryFor(agentkit.SessionID(want))
			if !ok {
				t.Fatalf("missing event delivery matching follow-up session %s", want)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if _, err := p.inbox.Receive(ctx); err != nil {
				t.Fatal(err)
			}
			if !fail {
				if rc.messageID != "om_root" || rc.chatID != "oc_dm" {
					t.Fatalf("invalid anchor: %+v", rc)
				}
				if err := p.sendText(ctx, agentkit.SessionID(want), "answer"); err != nil {
					t.Fatal(err)
				}
				if creates != 1 || replies != 1 {
					t.Fatalf("creates=%d replies=%d", creates, replies)
				}
			}
		})
	}
}

func eventThreadTestString(s string) *string { return &s }

func TestEventReceiptCardIncludesExistingResourceDetails(t *testing.T) {
	evt := parseCustomEvent("minutes.minute.generated_v1", []byte(`{"header":{"event_id":"event-123","create_time":"1793629636702"},"event":{"minute_token":"minute-123","minute_source":{"source_entity_id":7703573987080277776,"source_type":"meeting"},"subscriber_ids":[{"open_id":"private-user"}],"access_token":"private-credential"}}`))
	raw, err := json.Marshal(renderCardMap(eventReceiptCard(evt), ""))
	if err != nil {
		t.Fatal(err)
	}
	card := string(raw)
	for _, value := range []string{"收到事件 minutes.minute.generated_v1，正在处理…", "事件已受理，处理完成后会在此汇报结果。", "event-123", "发生时间", "7703573987080277776", "minute-123", "meeting"} {
		if !strings.Contains(card, value) {
			t.Errorf("receipt missing %q: %s", value, card)
		}
	}
	for _, value := range []string{"private-user", "private-credential"} {
		if strings.Contains(card, value) {
			t.Errorf("receipt contains unrelated identity or credentials: %s", card)
		}
	}
}

func TestEventReceiptCardHandlesMissingDetails(t *testing.T) {
	raw, err := json.Marshal(renderCardMap(eventReceiptCard(customEvent{Event: caplarkevent.Event{Type: "custom.event", Raw: json.RawMessage(`invalid`)}}), ""))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "收到事件 custom.event，正在处理…") {
		t.Fatalf("missing fallback card title: %s", raw)
	}
	if strings.Contains(string(raw), "0001-") {
		t.Fatal("zero event timestamp shown")
	}
}
