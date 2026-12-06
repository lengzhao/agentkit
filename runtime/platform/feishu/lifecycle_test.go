package feishu

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	"github.com/lengzhao/agentkit/cap/interaction"
	"github.com/lengzhao/agentkit/runtime/platform/common"
)

func TestReceiveReportsWebhookListenFailure(t *testing.T) {
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	p := &Platform{platformTag: "lark", encryptKey: "test", port: port, callbackPath: "/callback", inbox: common.NewInbox(1)}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err = p.Receive(ctx)
	if err == nil || errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "address already in use") {
		t.Fatalf("Receive error = %v; want listen failure", err)
	}
	// A second Receive must report the same terminal failure, not hang.
	_, again := p.Receive(ctx)
	if again == nil || again.Error() != err.Error() {
		t.Fatalf("second error = %v, first = %v", again, err)
	}
}

func TestReceiveReportsWebSocketStartupFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			w.Write([]byte(`{"code":0,"tenant_access_token":"test","expire":7200}`))
		case "/open-apis/bot/v3/info":
			w.Write([]byte(`{"code":0,"bot":{"open_id":"bot"}}`))
		default:
			w.Write([]byte(`{"code":100004034,"msg":"invalid app credentials"}`))
		}
	}))
	defer srv.Close()
	p := &Platform{platformTag: "lark", domain: srv.URL, appID: "test", appSecret: "test", client: lark.NewClient("test", "test", lark.WithOpenBaseUrl(srv.URL)), inbox: common.NewInbox(1)}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := p.Receive(ctx)
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Receive error = %v; want websocket startup failure", err)
	}
}

type lifecycleInteractionHandler struct{ started, finished chan struct{} }

func (h *lifecycleInteractionHandler) HandleInteraction(ctx context.Context, _ interaction.Event) (bool, error) {
	close(h.started)
	<-ctx.Done()
	close(h.finished)
	return true, ctx.Err()
}
func TestCardInteractionUsesPlatformLifecycle(t *testing.T) {
	h := &lifecycleInteractionHandler{make(chan struct{}), make(chan struct{})}
	p := &Platform{platformTag: "lark", interactionHandlers: []interaction.Handler{h}, inbox: common.NewInbox(1)}
	host, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.ingressExecutor().Bind(host)
	if _, err := p.onCardAction(testCardEvent("custom")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.started:
	case <-time.After(time.Second):
		t.Fatal("handler did not start")
	}
	cancel()
	select {
	case <-h.finished:
	case <-time.After(time.Second):
		t.Fatal("card handler detached from platform lifetime")
	}
	if err := p.ingressExecutor().Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestRejectedCardAdmissionRemainsRetryable(t *testing.T) {
	p, h := interactionPlatform()
	p.ingressOnce.Do(func() { p.ingressWork = common.NewKeyedExecutor(1, 1) })
	release, started := make(chan struct{}), make(chan struct{})
	p.queueIngress("busy", func(context.Context) { close(started); <-release })
	<-started
	p.queueIngress("busy", func(context.Context) {})
	_, err := p.onCardAction(testCardEvent("custom"))
	if !errors.Is(err, common.ErrExecutorFull) {
		t.Errorf("admission error=%v", err)
	}
	close(release)
	// Use a FIFO marker to wait until the occupied key's backlog has drained.
	deadline := time.After(time.Second)
	for {
		_, err = p.onCardAction(testCardEvent("custom"))
		if err == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("queue did not drain")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	waitInteraction(t, h)
	p.ingressExecutor().Stop(context.Background())
}
