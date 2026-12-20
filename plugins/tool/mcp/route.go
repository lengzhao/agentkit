package mcp

import (
	"context"
	"fmt"

	"github.com/lengzhao/agentkit/runtime/rctx"
)

// Resolve again at execution time so a prepared call cannot cross routes.
func (p *mcpProvider) routeServers(ctx context.Context) ([]serverConfig, error) {
	if p.sessionMCP == nil {
		return nil, nil
	}
	specs, err := p.sessionMCP.SessionMCPServers(ctx)
	if err != nil {
		return nil, err
	}
	route := rctx.RouteRefFromContext(ctx)
	var out []serverConfig
	seen := map[string]bool{}
	for _, spec := range specs {
		h := spec.HTTP
		if h == nil || h.Name == "" || h.URL == "" || seen[h.Name] || route.Instance == "" {
			return nil, fmt.Errorf("tool/mcp: expected a unique named HTTP server and platform instance")
		}
		seen[h.Name] = true
		key := route.Platform + "\x00" + route.Instance + "\x00" + h.Name
		cfg := serverConfig{routeKey: key, Name: h.Name, Type: "streamable-http", URL: h.URL, Headers: cloneStringMap(h.Headers), TimeoutSeconds: 60}
		out = append(out, cfg)
	}
	return out, nil
}
