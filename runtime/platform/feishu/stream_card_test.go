package feishu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lengzhao/agentkit"
	capsession "github.com/lengzhao/agentkit/cap/session"
	"github.com/lengzhao/agentkit/runtime/rctx"
)

func TestRichCardPatchKeepsSingleProgressHandleAcrossEvents(t *testing.T) {
	p := &Platform{
		showThinking:       true,
		showToolProgress:   true,
		useInteractiveCard: true,
	}
	sessionID := agentkit.SessionID("session-rich-patch")
	st := p.streamState(sessionID)
	st.lock()
	st.thinking = "plan"
	st.bodyText = "hello"
	st.toolStepIdx = make(map[int]int)
	st.startedAt = time.Now()
	st.lastProgressUpdate = time.Now().Add(-time.Second)
	st.unlock()

	ev := agentkit.OutboundEvent{AgentID: "parent"}
	if err := p.handleRichStreamUpdate(context.Background(), sessionID, ev, agentkit.AssistantMessageEvent{
		Type:  agentkit.AssistantEventThinkingDelta,
		Delta: "more",
	}); err != nil {
		t.Fatal(err)
	}
	if err := p.handleRichStreamUpdate(context.Background(), sessionID, ev, agentkit.AssistantMessageEvent{
		Type:         agentkit.AssistantEventToolCallStart,
		ContentIndex: 1,
		ToolName:     "Read",
	}); err != nil {
		t.Fatal(err)
	}

	st.lock()
	defer st.unlock()
	if st.thinking != "planmore" {
		t.Fatalf("thinking should accumulate, got %q", st.thinking)
	}
	if len(st.steps) != 1 || st.steps[0].Name != "Read" {
		t.Fatalf("steps = %#v", st.steps)
	}
}

func TestApplyRichStreamEventToolAndThinking(t *testing.T) {
	p := &Platform{
		showThinking:     true,
		showToolProgress: true,
	}
	st := &streamState{toolStepIdx: make(map[int]int)}

	if !p.applyRichStreamEvent(st, agentkit.AssistantMessageEvent{
		Type:  agentkit.AssistantEventThinkingDelta,
		Delta: "plan",
	}) {
		t.Fatal("expected thinking delta to update state")
	}
	if st.thinking != "plan" {
		t.Fatalf("thinking = %q", st.thinking)
	}

	if !p.applyRichStreamEvent(st, agentkit.AssistantMessageEvent{
		Type:         agentkit.AssistantEventToolCallStart,
		ContentIndex: 1,
		ToolName:     "Read",
	}) {
		t.Fatal("expected tool start to update state")
	}
	if len(st.steps) != 1 || st.steps[0].Name != "Read" {
		t.Fatalf("steps = %#v", st.steps)
	}

	if !p.applyRichStreamEvent(st, agentkit.AssistantMessageEvent{
		Type:         agentkit.AssistantEventToolCallEnd,
		ContentIndex: 1,
		ToolCall:     &agentkit.ToolCall{Name: "Read", Input: []byte(`{"path":"README.md"}`)},
	}) {
		t.Fatal("expected tool end to update state")
	}
	if !st.steps[0].Done {
		t.Fatalf("step not done: %#v", st.steps[0])
	}
	if st.steps[0].Status != "called" {
		t.Fatalf("call step status = %q, want called", st.steps[0].Status)
	}
	if st.steps[0].Success != nil {
		t.Fatalf("call step should not carry success flag: %#v", st.steps[0])
	}

	if !p.applyToolResult(st, agentkit.ToolResult{
		ID:      "call_1",
		Name:    "Read",
		Content: "hello agentkit",
	}) {
		t.Fatal("expected tool result to update state")
	}
	if len(st.steps) != 2 || st.steps[1].Kind != toolStepKindToolResult {
		t.Fatalf("steps = %#v", st.steps)
	}
	if st.steps[1].Result != "hello agentkit" {
		t.Fatalf("result step = %#v", st.steps[1])
	}

	if p.applyRichStreamEvent(st, agentkit.AssistantMessageEvent{
		Type:  agentkit.AssistantEventTextDelta,
		Delta: "hello",
	}) {
		t.Fatal("text delta should be handled by body lane, not applyRichStreamEvent")
	}
}

func TestRichStreamUpdateIgnoresThinkingWhenDisabled(t *testing.T) {
	p := &Platform{showThinking: false}
	st := &streamState{}
	if p.applyRichStreamEvent(st, agentkit.AssistantMessageEvent{
		Type:  agentkit.AssistantEventThinkingDelta,
		Delta: "secret",
	}) {
		t.Fatal("should ignore thinking when showThinking is false")
	}
}

func TestRichCardMessageStartPreservesToolSteps(t *testing.T) {
	p := &Platform{useInteractiveCard: true, showToolProgress: true}
	sessionID := agentkit.SessionID("session-unified-steps")
	st := p.streamState(sessionID)
	st.lock()
	st.steps = []toolStep{{Kind: toolStepKindTool, Name: "Read", Summary: "hello.txt", Done: true}}
	st.thinking = "plan"
	st.bodyText = "partial answer"
	st.unlock()

	if err := p.handleRichStreamMessageStart(context.Background(), sessionID); err != nil {
		t.Fatal(err)
	}

	st.lock()
	defer st.unlock()
	if len(st.steps) != 1 || st.steps[0].Name != "Read" {
		t.Fatalf("expected tool steps to persist across messages, got %#v", st.steps)
	}
	if st.thinking != "plan" {
		t.Fatalf("thinking should persist, got %q", st.thinking)
	}
	if st.bodyText != "" {
		t.Fatalf("bodyText should reset for new message, got %q", st.bodyText)
	}
	if st.committedBodyText != "partial answer" {
		t.Fatalf("committedBodyText = %q, want partial answer preserved", st.committedBodyText)
	}
}

func TestRichStreamToolCallStartSeparatesInterleavedText(t *testing.T) {
	// ACP agents stream text → tool → text inside one message; each text step
	// must render as its own paragraph rather than being glued together.
	p := &Platform{useInteractiveCard: true}
	sessionID := agentkit.SessionID("session-interleaved-text")
	st := p.richStreamState(sessionID)
	st.lock()
	st.bodyText = "第一步说明。"
	st.unlock()

	for _, typ := range []agentkit.AssistantMessageEventType{agentkit.AssistantEventToolCallStart, agentkit.AssistantEventThinkingStart} {
		if err := p.handleRichStreamUpdate(context.Background(), sessionID, agentkit.OutboundEvent{}, agentkit.AssistantMessageEvent{Type: typ}); err != nil {
			t.Fatal(err)
		}
	}

	st.lock()
	st.bodyText = "第二步说明。"
	got := st.richCardDisplayBody()
	st.unlock()
	want := "第一步说明。" + richCardBodySegmentSeparator + "第二步说明。"
	if got != want {
		t.Fatalf("display body = %q, want %q", got, want)
	}
}

func TestRichStreamThinkingDeltaWithoutStartSeparatesText(t *testing.T) {
	// ACP emits thought chunks as ThinkingDelta only (no ThinkingStart).
	p := &Platform{useInteractiveCard: true}
	sessionID := agentkit.SessionID("session-acp-thinking-delta")
	st := p.richStreamState(sessionID)
	st.lock()
	st.bodyText = "先说明。"
	st.unlock()

	if err := p.handleRichStreamUpdate(context.Background(), sessionID, agentkit.OutboundEvent{}, agentkit.AssistantMessageEvent{Type: agentkit.AssistantEventThinkingDelta, Delta: "plan"}); err != nil {
		t.Fatal(err)
	}

	st.lock()
	st.bodyText = "再执行。"
	got := st.richCardDisplayBody()
	st.unlock()
	if want := "先说明。" + richCardBodySegmentSeparator + "再执行。"; got != want {
		t.Fatalf("display body = %q, want %q", got, want)
	}
}

func TestRichCardDisplayBodyJoinsCommittedAndInflight(t *testing.T) {
	t.Parallel()
	st := &streamState{committedBodyText: "first", bodyText: "second"}
	got := st.richCardDisplayBody()
	want := "first" + richCardBodySegmentSeparator + "second"
	if got != want {
		t.Fatalf("display body = %q, want %q", got, want)
	}
}

func TestOutboundStreamKeyUsesReplyTo(t *testing.T) {
	t.Parallel()
	event := agentkit.OutboundEvent{
		Route: rctx.BuildSessionRoute(agentkit.SessionRouteInput{
			Platform:   "feishu",
			DeliveryID: agentkit.SessionID("feishu:oc_chat:u:U1"),
			ReplyTo:    "om_msg_1",
		}),
	}
	got := outboundStreamKey(event)
	want := agentkit.SessionID("feishu:oc_chat:u:U1:reply:om_msg_1")
	if got != want {
		t.Fatalf("stream key = %q, want %q", got, want)
	}
}

func TestOutboundStreamKeyPrefersTurnID(t *testing.T) {
	t.Parallel()
	event := agentkit.OutboundEvent{
		TurnID: "turn-abc",
		Route: rctx.BuildSessionRoute(agentkit.SessionRouteInput{
			Platform:   "feishu",
			DeliveryID: agentkit.SessionID("feishu:oc_chat:u:U1"),
			ReplyTo:    "om_msg_1",
		}),
	}
	got := outboundStreamKey(event)
	if got != agentkit.SessionID("turn-abc") {
		t.Fatalf("stream key = %q, want turn-abc", got)
	}
}

func TestStreamKeyCapturesRouteIntoState(t *testing.T) {
	t.Parallel()
	p := &Platform{}
	delivery := agentkit.SessionID("feishu:oc_chat:u:U1")
	p.deliveries.Store(delivery, replyContext{chatID: "oc_chat"})
	ev := agentkit.OutboundEvent{
		TurnID: "turn-abc",
		Route: rctx.BuildSessionRoute(agentkit.SessionRouteInput{
			Platform:   "feishu",
			DeliveryID: delivery,
			ReplyTo:    "om_msg",
		}),
		Type: agentkit.EventTurnStart,
	}
	key := p.streamKeyForOutbound(ev)
	if key != agentkit.SessionID("turn-abc") {
		t.Fatalf("stream key = %q, want turn-abc", key)
	}
	rc, ok := p.replyContextForStream(key)
	if !ok {
		t.Fatal("expected reply context from captured route")
	}
	if rc.messageID != "om_msg" {
		t.Fatalf("messageID = %q, want om_msg", rc.messageID)
	}
	if got := p.deliveryForStream(key); got != delivery {
		t.Fatalf("delivery = %q, want %q", got, delivery)
	}
}

func TestReplyContextForStreamLegacyKey(t *testing.T) {
	t.Parallel()
	p := &Platform{}
	delivery := agentkit.SessionID("feishu:oc_chat:u:U1")
	p.deliveries.Store(delivery, replyContext{chatID: "oc_chat"})
	legacyKey := agentkit.SessionID("feishu:oc_chat:u:U1:reply:om_trigger")
	rc, ok := p.replyContextForStream(legacyKey)
	if !ok {
		t.Fatal("expected reply context from legacy key")
	}
	if rc.messageID != "om_trigger" {
		t.Fatalf("messageID = %q, want om_trigger", rc.messageID)
	}
}

func TestStreamFlushDelay(t *testing.T) {
	interval := 800 * time.Millisecond
	if streamFlushDelay(time.Time{}, interval) != 0 {
		t.Fatal("zero last update should flush immediately")
	}
	recent := time.Now()
	if d := streamFlushDelay(recent, interval); d <= 0 || d > interval {
		t.Fatalf("recent update delay = %v, want (0, %v]", d, interval)
	}
	stale := time.Now().Add(-interval)
	if streamFlushDelay(stale, interval) != 0 {
		t.Fatal("stale update should flush immediately")
	}
}

func TestHandleRichTurnEndDoesNotDeadlockWithBodyFlushTimer(t *testing.T) {
	p := &Platform{useInteractiveCard: true}
	sessionID := agentkit.SessionID("session-turn-end-deadlock")
	p.richStreamState(sessionID)
	p.scheduleBodyFlush(sessionID, p.streamState(sessionID))

	done := make(chan struct{})
	go func() {
		_ = p.handleRichTurnEnd(context.Background(), sessionID, capsession.TurnEndData{Steps: 1})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handleRichTurnEnd deadlocked while holding stream mutex")
	}
}

func TestAsyncStreamKeyParsing(t *testing.T) {
	parent := agentkit.SessionID("feishu:oc_test:u:ou_1:reply:om_parent")
	asyncKey := asyncStreamKey(parent, "job-1")
	if got := deliveryFromStreamKey(asyncKey); got != agentkit.SessionID("feishu:oc_test:u:ou_1") {
		t.Fatalf("delivery = %q", got)
	}
	if got := replyToFromStreamKey(asyncKey); got != "om_parent" {
		t.Fatalf("replyTo = %q", got)
	}
	// 无 reply 段的父 key 也应正确剥离 async 后缀。
	plain := agentkit.SessionID("feishu:oc_test")
	if got := deliveryFromStreamKey(asyncStreamKey(plain, "j")); got != plain {
		t.Fatalf("delivery = %q", got)
	}
	if got := replyToFromStreamKey(asyncStreamKey(plain, "j")); got != "" {
		t.Fatalf("replyTo = %q", got)
	}
}

func TestScheduleRichCardKeepaliveReschedules(t *testing.T) {
	p := &Platform{}
	sessionID := agentkit.SessionID("session-keepalive")
	st := p.streamState(sessionID)

	// 无卡片时不排心跳。
	p.scheduleRichCardKeepalive(sessionID, p.streamState(sessionID))
	st.lock()
	if st.keepaliveTimer != nil {
		st.unlock()
		t.Fatal("expected no keepalive timer without progress handle")
	}
	st.progressHandle = &feishuPreviewHandle{messageID: "m1"}
	st.unlock()

	p.scheduleRichCardKeepalive(sessionID, p.streamState(sessionID))
	st.lock()
	first := st.keepaliveTimer
	st.unlock()
	if first == nil {
		t.Fatal("expected keepalive timer")
	}

	// 再次调用应重置定时器（心跳窗口随成功 flush 后移）。
	p.scheduleRichCardKeepalive(sessionID, p.streamState(sessionID))
	st.lock()
	second := st.keepaliveTimer
	st.unlock()
	if second == nil || second == first {
		t.Fatal("expected keepalive timer to be rescheduled")
	}

	// clearStream 必须停掉心跳，避免 turn 结束后泄漏。
	p.clearStreamState(sessionID)
	st.lock()
	if st.keepaliveTimer != nil {
		st.unlock()
		t.Fatal("expected keepalive timer stopped after clearStream")
	}
	st.unlock()
}

func TestOnRichCardKeepaliveAfterStreamCleared(t *testing.T) {
	p := &Platform{}
	sessionID := agentkit.SessionID("session-keepalive-cleared")
	st := p.streamState(sessionID)
	st.lock()
	st.progressHandle = &feishuPreviewHandle{messageID: "m1"}
	st.unlock()
	p.clearStreamState(sessionID)

	// state 已删除：回调应直接返回，且不得重建 state。
	p.onRichCardKeepalive(sessionID, st)
	if _, ok := p.streams.Load(sessionID); ok {
		t.Fatal("keepalive callback must not recreate cleared stream state")
	}
}

func TestBodyStreamClosedDisablesElementStream(t *testing.T) {
	p := &Platform{}
	st := p.streamState(agentkit.SessionID("session-stream-closed"))
	handle := &feishuPreviewHandle{messageID: "m1", cardID: "c1"}

	st.lock()
	st.progressHandle = handle
	st.unlock()
	if !p.canRichCardStreamBody(st, handle) {
		t.Fatal("expected body stream allowed on fresh card")
	}

	// 300309 后应标记关闭，后续直接走整卡 patch。
	err := errors.New("lark: stream card content code=300309 msg=ErrMsg: streaming mode is closed; ")
	if !isStreamClosedError(err) {
		t.Fatal("expected stream closed error detected")
	}
	st.lock()
	st.bodyStreamClosed = true
	st.unlock()
	if p.canRichCardStreamBody(st, handle) {
		t.Fatal("expected body stream disabled after 300309")
	}

	if isStreamClosedError(errors.New("code=999999 other")) {
		t.Fatal("unrelated error must not be treated as stream closed")
	}
	if isStreamClosedError(nil) {
		t.Fatal("nil error must not be treated as stream closed")
	}
}

func TestCreateProgressCardBackoff(t *testing.T) {
	// useInteractiveCard=false → SendPreviewStart 返回 errNotSupported，模拟持续创建失败。
	p := &Platform{}
	sessionID := agentkit.SessionID("session-create-backoff")

	// 第一次失败：记录退避窗口。
	if _, err := p.createProgressCard(context.Background(), p.streamState(sessionID), replyContext{}, "{}"); err == nil {
		t.Fatal("expected create error")
	}
	st := p.streamState(sessionID)
	st.lock()
	if st.createFailCount != 1 || st.nextCreateAfter.IsZero() {
		st.unlock()
		t.Fatalf("expected backoff recorded, count=%d after=%v", st.createFailCount, st.nextCreateAfter)
	}
	st.unlock()

	// 退避窗口内不再打 API，直接返回 cooldown。
	if _, err := p.createProgressCard(context.Background(), p.streamState(sessionID), replyContext{}, "{}"); !errors.Is(err, errRichCardCreateCooldown) {
		t.Fatalf("expected cooldown error, got %v", err)
	}
	st.lock()
	if st.createFailCount != 1 {
		st.unlock()
		t.Fatalf("cooldown attempt should not increment fail count, got %d", st.createFailCount)
	}
	st.unlock()

	// 退避窗口过后允许重试（仍失败，退避加深）。
	st.lock()
	st.nextCreateAfter = time.Now().Add(-time.Second)
	st.unlock()
	if _, err := p.createProgressCard(context.Background(), p.streamState(sessionID), replyContext{}, "{}"); err == nil || errors.Is(err, errRichCardCreateCooldown) {
		t.Fatalf("expected real create error after cooldown, got %v", err)
	}
	st.lock()
	if st.createFailCount != 2 {
		st.unlock()
		t.Fatalf("expected fail count 2, got %d", st.createFailCount)
	}
	st.unlock()
}

// TestFlushRichCardUpdateFailureNeverSendsNewMessage 是「更新模式」的核心回归
// 测试：进度卡中途更新失败绝不重建新消息——handle 保留、
// 不发任何新 IM 消息，内容随下一次成功 flush 在同一张卡上补齐。
// 这是线上「单 turn 多响应框」的根治路径。
func TestFlushRichCardUpdateFailureNeverSendsNewMessage(t *testing.T) {
	var imCalls atomic.Int32 // IM 消息发送（Reply/Create）次数：必须始终为 0
	p, srv := newCardkitMockPlatform(cardkitMockHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages"):
			imCalls.Add(1)
			_, _ = w.Write([]byte(`{"code":0,"msg":"success","data":{"message_id":"m_new"}}`))
		default:
			// CardKit 更新持续失败（非 transient 的 JSON 错误，快速返回）。
			_, _ = w.Write([]byte(`{"code":99999,"msg":"boom"}`))
		}
	}))
	defer srv.Close()
	p.useInteractiveCard = true

	streamKey := agentkit.SessionID("lark:oc_test:reply:om_trigger")
	st := p.richStreamState(streamKey)
	old := &feishuPreviewHandle{messageID: "m1", chatID: "oc_test", cardID: "c1"}
	st.lock()
	st.progressHandle = old
	st.bodyText = "hello"
	st.unlock()

	for i := 0; i < 3; i++ {
		if err := p.flushRichCard(context.Background(), streamKey, true); err != nil {
			t.Fatalf("flush %d: %v", i, err)
		}
	}
	p.clearStreamState(streamKey)

	st.lock()
	defer st.unlock()
	if st.progressHandle != old {
		t.Fatal("update failure must keep the same card handle (update mode, no recreate)")
	}
	if st.updateFailCount != 3 {
		t.Fatalf("expected 3 consecutive failures recorded, got %d", st.updateFailCount)
	}
	if got := imCalls.Load(); got != 0 {
		t.Fatalf("mid-turn update failure must never send a new message, got %d sends", got)
	}
}

// TestFinalizeTurnEndRecallsStaleCardAfterReplacement：定稿 patch 与挽救均失败时，
// 另发新最终卡成功后必须撤回旧卡（先发后撤，任何时刻答复不丢），
// 避免会话里同时存在过时进度卡与最终卡两张气泡。
func TestFinalizeTurnEndRecallsStaleCardAfterReplacement(t *testing.T) {
	var mu sync.Mutex
	var order []string
	record := func(ev string) {
		mu.Lock()
		order = append(order, ev)
		mu.Unlock()
	}
	p, srv := newCardkitMockPlatform(cardkitMockHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/open-apis/cardkit/v1/cards":
			_, _ = w.Write([]byte(`{"code":0,"msg":"success","data":{"card_id":"c2"}}`))
		case strings.Contains(r.URL.Path, "/settings"):
			_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/open-apis/cardkit/v1/cards/"):
			// 定稿 patch（CardKit 实体更新）持续失败。
			_, _ = w.Write([]byte(`{"code":99999,"msg":"boom"}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages/"):
			record("delete")
			_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reply"):
			record("reply")
			_, _ = w.Write([]byte(`{"code":0,"msg":"success","data":{"message_id":"m2"}}`))
		default:
			_, _ = w.Write([]byte(`{"code":99999,"msg":"boom"}`))
		}
	}))
	defer srv.Close()
	p.useInteractiveCard = true

	old := &feishuPreviewHandle{messageID: "m1", chatID: "oc_test", cardID: "c1"}
	rc := replyContext{chatID: "oc_test", messageID: "om_trigger"}
	content := `{"schema":"2.0","body":{"elements":[{"tag":"markdown","content":"final answer"}]}}`
	p.finalizeRichTurnEndAsync(context.Background(), agentkit.SessionID("turn-finalize-recall"), &streamState{},
		old, content, "final answer", "", capsession.TurnEndData{}, agentkit.SessionID("lark:oc_test"), rc, true)

	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := len(order)
		mu.Unlock()
		if n >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 || order[0] != "reply" || order[1] != "delete" {
		t.Fatalf("expected [reply delete] (send new final card, then recall stale one), got %v", order)
	}
}

// TestRichBodyDeltaThrottleCapsFlushRate：快模型高频 delta 下，写请求速率必须被
// 压到 1/interval——立即 flush 需要「间隔 + 最小增量」同时满足，
// 否则由防抖定时器在间隔边界兜底一次。回归：旧实现 minRunes 为 OR 条件，
// 10 次连续 delta 会产生约 10 次立即写请求。
func TestRichBodyDeltaThrottleCapsFlushRate(t *testing.T) {
	var streamCalls atomic.Int32
	p, srv := newCardkitMockPlatform(cardkitMockHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/elements/") {
			streamCalls.Add(1)
		}
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer srv.Close()
	p.useInteractiveCard = true

	streamKey := agentkit.SessionID("lark:oc_test:reply:om_trigger")
	st := p.richStreamState(streamKey)
	st.lock()
	st.progressHandle = &feishuPreviewHandle{messageID: "m1", chatID: "oc_test", cardID: "c1"}
	st.lastProgressUpdate = time.Now() // 刚 flush 过：后续 delta 距间隔起点很近
	st.status = cardStatusWorking      // 已进入正文态：不触发 panel 版本切换，走 200ms 元素流式
	st.unlock()

	chunk := strings.Repeat("x", 100) // 每个 delta 都超过 minRunes(20)
	for i := 0; i < 10; i++ {
		if err := p.handleRichBodyDelta(context.Background(), streamKey, chunk); err != nil {
			t.Fatalf("delta %d: %v", i, err)
		}
	}
	// 间隔未到：不允许任何立即 flush（旧实现此处已约 10 次写请求）。
	if got := streamCalls.Load(); got != 0 {
		t.Fatalf("throttle bypassed: %d immediate stream writes within one interval", got)
	}
	// 防抖定时器在间隔边界兜底：最终恰好一次 flush 带上全部累积内容。
	time.Sleep(400 * time.Millisecond)
	if got := streamCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 debounced flush, got %d", got)
	}
	p.clearStreamState(streamKey)
}

func TestScheduleBodyFlushSetsTimerOnce(t *testing.T) {
	p := &Platform{}
	sessionID := agentkit.SessionID("session-body-timer")
	st := p.streamState(sessionID)
	st.lock()
	st.steps = []toolStep{{Kind: toolStepKindTool, Name: "Read", Summary: "a.go"}}
	st.lastProgressUpdate = time.Now()
	st.unlock()

	p.scheduleBodyFlush(sessionID, p.streamState(sessionID))
	st.lock()
	first := st.bodyFlushTimer
	st.unlock()
	if first == nil {
		t.Fatal("expected body flush timer")
	}

	p.scheduleBodyFlush(sessionID, p.streamState(sessionID))
	st.lock()
	second := st.bodyFlushTimer
	st.unlock()
	if first != second {
		t.Fatal("expected pending body flush timer to be reused")
	}
	first.Stop()
}

func TestToolCallEndMatchesByCallIDWithSharedContentIndex(t *testing.T) {
	p := &Platform{showToolProgress: true}
	st := &streamState{toolStepIdx: make(map[int]int)}

	const sharedIdx = 2
	if !p.applyRichStreamEvent(st, agentkit.AssistantMessageEvent{
		Type:         agentkit.AssistantEventToolCallStart,
		ContentIndex: sharedIdx,
		ID:           "call_a",
		ToolName:     "Shell",
	}) {
		t.Fatal("tool a start")
	}
	if !p.applyRichStreamEvent(st, agentkit.AssistantMessageEvent{
		Type:         agentkit.AssistantEventToolCallStart,
		ContentIndex: sharedIdx,
		ID:           "call_b",
		ToolName:     "Grep",
	}) {
		t.Fatal("tool b start")
	}
	if !p.applyRichStreamEvent(st, agentkit.AssistantMessageEvent{
		Type:         agentkit.AssistantEventToolCallEnd,
		ContentIndex: sharedIdx,
		ID:           "call_a",
	}) {
		t.Fatal("tool a end")
	}
	if !st.steps[0].Done || st.steps[1].Done {
		t.Fatalf("expected only first tool done, steps=%#v", st.steps)
	}
}

func TestBuildRichCardKeepsToolPanelAfterFinalizedSteps(t *testing.T) {
	steps := []toolStep{{
		Kind:    toolStepKindTool,
		Name:    "bash",
		Summary: "date",
		Status:  "called",
		Done:    true,
	}}
	card := buildRichCard(cardStatusDone, "", steps, "当前时间", false, 2*time.Second)
	if !strings.Contains(card, "已调用 1 个工具") {
		t.Fatalf("card missing tool panel title: %s", card)
	}
	if !strings.Contains(card, "collapsible_panel") {
		t.Fatalf("card missing collapsible panel: %s", card)
	}
}

func TestBuildRichCardEmptyWithoutContent(t *testing.T) {
	t.Parallel()
	if got := buildRichCard(cardStatusWorking, "", nil, "", true, time.Second); got != "" {
		t.Fatalf("content-free working segment must yield empty card, got %q", got)
	}
	if got := buildRichCard(cardStatusThinking, "", nil, "  ", false, time.Second); got != "" {
		t.Fatalf("content-free thinking segment must yield empty card, got %q", got)
	}
}

func TestBuildRichCardTerminalKeepsStatusLine(t *testing.T) {
	t.Parallel()
	got := buildRichCard(cardStatusDone, "", nil, "", false, 2*time.Second)
	if !strings.Contains(got, "☑️") {
		t.Fatalf("terminal card must keep status line, got %q", got)
	}
}

// 零输出消息段（如 ACP follow-up turn 无可见内容）不得创建空卡片气泡。
func TestRichMessageEndSkipsCardForEmptySegment(t *testing.T) {
	t.Parallel()
	p := &Platform{useInteractiveCard: true, showToolProgress: true}
	delivery := agentkit.SessionID("feishu:oc_chat:u:U1")
	p.deliveries.Store(delivery, replyContext{chatID: "oc_chat"})
	event := agentkit.OutboundEvent{
		TurnID: "turn-empty",
		Route: rctx.BuildSessionRoute(agentkit.SessionRouteInput{
			Platform:   "feishu",
			DeliveryID: delivery,
			ReplyTo:    "om_msg",
		}),
		Type: agentkit.EventMessageEnd,
		Data: rctx.MarshalOutboundData(agentkit.MessageEndPayload{
			Message: agentkit.ModelMessage{Role: "assistant"},
		}),
	}
	if err := p.handleRichStreamMessageEnd(context.Background(), event); err != nil {
		t.Fatalf("handleRichStreamMessageEnd: %v", err)
	}
	streamKey := p.streamKeyForOutbound(event)
	st := p.streamState(streamKey)
	st.lock()
	handle := st.progressHandle
	st.unlock()
	if handle != nil {
		t.Fatal("empty message segment must not create a progress card")
	}
}

func TestRichMessageEndFallbackIsScopedToCurrentMessage(t *testing.T) {
	for _, streamed := range []bool{false, true} {
		t.Run(fmt.Sprint(streamed), func(t *testing.T) {
			p := &Platform{useInteractiveCard: true}
			event := agentkit.OutboundEvent{Type: agentkit.EventMessageEnd, Data: rctx.MarshalOutboundData(agentkit.MessageEndPayload{Message: agentkit.ModelMessage{Role: "assistant", Content: []agentkit.ContentPart{{Type: "text", Text: "second message"}}}})}
			key := p.streamKeyForOutbound(event)
			// Exercise the real prior-message and current-message transitions.
			if err := p.handleRichBodyDelta(context.Background(), key, "first message"); err != nil {
				t.Fatal(err)
			}
			if err := p.handleRichStreamMessageStart(context.Background(), key); err != nil {
				t.Fatal(err)
			}
			if streamed {
				if err := p.handleRichBodyDelta(context.Background(), key, "second message"); err != nil {
					t.Fatal(err)
				}
				if err := p.handleRichStreamUpdate(context.Background(), key, event, agentkit.AssistantMessageEvent{Type: agentkit.AssistantEventToolCallStart}); err != nil {
					t.Fatal(err)
				}
			}
			if err := p.handleRichStreamMessageEnd(context.Background(), event); err != nil {
				t.Fatal(err)
			}
			st := p.streamState(key)
			if !strings.Contains(st.finalizedBodyText, "first message") || strings.Count(st.finalizedBodyText, "second message") != 1 {
				t.Fatalf("body=%q", st.finalizedBodyText)
			}
		})
	}
}
