//go:build integration

package integration_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/runtime/rctx"
	"github.com/lengzhao/agentkit/runtime/runner"
	"github.com/lengzhao/agentkit/testing/presettest"
	"github.com/lengzhao/pluginkit/build"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func TestIntegrationTaskloomMCPAccounts(t *testing.T) {
	handlers := map[string]http.Handler{}
	for _, id := range []string{"work", "personal"} {
		s := server.NewMCPServer(id, "1.0", server.WithToolCapabilities(false))
		s.AddTool(mcp.NewTool("read_task", mcp.WithDescription(id)), func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return mcp.NewToolResultText(id), nil
		})
		handlers["Bearer "+id] = server.NewStreamableHTTPServer(s)
	}
	var revoked atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := handlers[r.Header.Get("Authorization")]
		if h == nil {
			http.Error(w, "unauthorized", 401)
			return
		}
		id := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch r.URL.Path {
		case "/v1/me":
			fmt.Fprintf(w, `{"Tenant":"test","Subject":%q,"Kind":"agent","Prompt":%q}`, id, "role-"+id)
		case "/v1/changes":
			fmt.Fprint(w, `{"Cursor":"1"}`)
		case "/v1/tasks":
			fmt.Fprint(w, `[{"Task":{"ID":"same-task"},"ForMe":true}]`)
		case "/v1/tasks/same-task":
			fmt.Fprintf(w, `{"Task":{"ID":"same-task","Title":%q}}`, id)
		case "/v1/mcp":
			if id == "work" && revoked.Load() {
				http.Error(w, "revoked", http.StatusUnauthorized)
				return
			}
			h.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("TASKLOOM_API_URL", srv.URL+"/v1/")
	t.Setenv("TASKLOOM_WORK_KEY", "Bearer work")
	t.Setenv("TASKLOOM_PERSONAL_KEY", "Bearer personal")
	t.Setenv("DEEPSEEK_API_KEY", "test")
	doc := presettest.Load(t, "presets/taskloom.yaml", "integration/testdata/taskloom-multi.yaml")
	_, result, err := build.Build[agentkit.Runner](context.Background(), doc.ToGraph(), doc.RootID)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.BindPlatformInstances(result); err != nil {
		t.Fatal(err)
	}
	var tools agentkit.ToolRuntime
	for _, inst := range build.CollectInstances[agentkit.ToolRuntime](result) {
		if inst.ID == "tools.taskloom" {
			tools = inst.Value
		}
	}
	if tools == nil {
		t.Fatal("missing tools")
	}
	var platform agentkit.Platform
	for _, inst := range build.CollectInstances[agentkit.Platform](result) {
		if inst.ID == "platform.default" {
			platform = inst.Value
		}
	}
	if platform == nil {
		t.Fatal("missing multiplex")
	}
	run, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	seen := map[string]bool{}
	turns := map[string]context.Context{}
	for range 2 {
		ev, err := platform.Receive(run)
		if err != nil {
			t.Fatal(err)
		}
		id := ev.Envelope.Route.Instance
		if (id != "work" && id != "personal") || !strings.Contains(ev.Message.Content[0].Text, id) {
			t.Fatalf("wrong source: %+v", ev)
		}

		text := ev.Message.Content[0].Text
		if strings.Contains(text, "role-") || !strings.Contains(text, "same-task") {
			t.Fatal("expected task wake without inline role for", id)
		}
		env := rctx.ResolveEnvelope(ev, rctx.DefaultRoutePolicy(agentkit.SessionScopeChannel))
		if seen[env.Conversation] || env.Conversation == "" {
			t.Fatal("shared conversation", env.Conversation)
		}
		seen[env.Conversation] = true
		env.AgentID = "taskloom"
		ctx := rctx.ApplyEnvelopeToContext(run, env)
		turns[id] = ctx
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 2; i++ {
				res, err := tools.Execute(ctx, agentkit.ToolCall{ID: "read", Name: "taskloom__read_task", Input: []byte("{}")})
				if err != nil || res.Content != id {
					t.Errorf("%s got %q, %v", id, res.Content, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	revoked.Store(true)
	call := agentkit.ToolCall{ID: "after-revoke", Name: "taskloom__read_task", Input: []byte("{}")}
	if res, err := tools.Execute(turns["work"], call); err == nil {
		t.Fatalf("revoked account succeeded: %q", res.Content)
	}
	if res, err := tools.Execute(turns["personal"], call); err != nil || res.Content != "personal" {
		t.Fatalf("unrelated account after revocation: %q, %v", res.Content, err)
	}
}
