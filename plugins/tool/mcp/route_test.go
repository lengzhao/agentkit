package mcp

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lengzhao/agentkit"
	capacp "github.com/lengzhao/agentkit/cap/acp"
	"github.com/lengzhao/agentkit/runtime/rctx"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

type testRouteProvider struct{ auth, url string }

func (p *testRouteProvider) SessionMCPServers(ctx context.Context) ([]capacp.SessionMCPServer, error) {
	if rctx.RouteRefFromContext(ctx).Platform != "example" {
		return nil, nil
	}
	return []capacp.SessionMCPServer{{HTTP: &capacp.HTTPMCPServer{Name: "example", URL: p.url, Headers: map[string]string{"Authorization": p.auth}}}}, nil
}

func TestPreparedMCPToolCannotCrossRoutes(t *testing.T) {
	source := &testRouteProvider{auth: "first", url: "http://localhost/mcp"}
	p := &mcpProvider{sessionMCP: source}
	route := func(instance string) context.Context {
		return rctx.WithRoute(context.Background(), agentkit.RouteRef{Platform: "example", Instance: instance})
	}
	servers, err := p.routeServers(route("a"))
	if err != nil || len(servers) != 1 {
		t.Fatal(servers, err)
	}
	a := &servers[0]
	for _, tc := range []struct {
		s   *serverConfig
		ctx context.Context
	}{
		{a, route("b")}, {a, context.Background()}, {nil, route("a")}, {a, route("")},
	} {
		tool := mcpTool{provider: p, routeServer: tc.s}
		if _, err := tool.Call(tc.ctx, nil); err == nil {
			t.Fatal("accepted stale tool")
		}
	}
	source.auth = "second"
	tool := mcpTool{provider: p, routeServer: a}
	if _, err := tool.Call(route("a"), nil); err == nil {
		t.Fatal("accepted stale credentials")
	}
}

func TestRouteCatalogFollowsConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx = rctx.WithRoute(ctx, agentkit.RouteRef{Platform: "example", Instance: "a"})
	s := server.NewMCPServer("test", "1", server.WithToolCapabilities(false))
	handler := func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return mcp.NewToolResultText("ok"), nil
	}
	s.AddTool(mcp.NewTool("first"), handler)
	srv := httptest.NewServer(server.NewStreamableHTTPServer(s))
	defer srv.Close()
	pool := newClientPool(0)
	p := &mcpProvider{pool: pool, sessionMCP: &testRouteProvider{url: srv.URL}}
	servers, err := p.routeServers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	key := pool.poolKey(ctx, servers[0])
	defer pool.evict(key)
	check := func(want int) {
		t.Helper()
		tools, err := p.ListTools(ctx)
		if err != nil || len(tools) != want {
			t.Fatalf("want %d tools, got %d: %v", want, len(tools), err)
		}
	}
	check(1)
	s.AddTool(mcp.NewTool("second"), handler)
	check(1)
	pool.evict(key)
	check(2)
}
