package taskloom

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestReceiveStreamAndRecovery(t *testing.T) {
	for _, mode := range []string{"push", "disconnect", "legacy", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			f := newFake()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			closed := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/changes/ws" {
					f.ServeHTTP(w, r)
					return
				}
				if r.Header.Get("Authorization") != "Bearer s" || r.URL.Query().Get("cursor") != "0" {
					t.Error("bad handshake")
					http.Error(w, "bad", 400)
					return
				}
				if mode != "cancel" {
					f.set(func() { f.inbox = []pending{{TaskID: "A", NextActor: "assignee", ForMe: true}} })
					f.commit("A", "alice", "comment", "wake")
				}
				if mode == "legacy" {
					http.NotFound(w, r)
					return
				}
				up := websocket.Upgrader{}
				c, err := up.Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer c.Close()
				if mode == "disconnect" {
					return
				}
				if mode == "cancel" {
					cancel()
				} else {
					if err := c.WriteJSON(changePage{Cursor: "1", Changes: []change{{TaskID: "A", Kind: "task.changed"}}}); err != nil {
						t.Error(err)
					}
				}
				c.SetReadDeadline(time.Now().Add(5 * time.Second))
				_, _, _ = c.ReadMessage()
				close(closed)
			}))
			defer srv.Close()
			cfg := Config{BaseURL: srv.URL + "/v1", PollSeconds: 10}
			cfg.SetDefaults()
			p := newPlatform(cfg, newClient(cfg.BaseURL, "Bearer s", time.Second))
			ev, err := p.Receive(ctx)
			if mode == "cancel" {
				if err != context.Canceled {
					t.Fatal(err)
				}
			} else if err != nil || p.cursor != "1" || !strings.Contains(ev.Message.Content[0].Text, "任务 A") {
				t.Fatalf("cursor=%s err=%v", p.cursor, err)
			}
			if mode == "push" || mode == "cancel" {
				if !p.retryStream.IsZero() {
					t.Error("unexpected fallback")
				}
				select {
				case <-closed:
				case <-time.After(2 * time.Second):
					t.Fatal("socket leaked")
				}
			}
		})
	}
}
