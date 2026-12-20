package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/lengzhao/agentkit/cap/credentials"
	"github.com/lengzhao/agentkit/runtime/rctx"
	mcpclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	mcplib "github.com/mark3labs/mcp-go/mcp"
)

type clientPool struct {
	mu       sync.Mutex
	sessions map[string]*serverSession
	idleTTL  time.Duration
	now      func() time.Time
	stopCh   chan struct{}
}

type serverSession struct {
	// Route catalogs follow connection lifetime. File-backed catalogs are refreshed by /mcp.
	catalogMu   sync.Mutex
	catalog     []toolDefinition
	fingerprint string
	client      *mcpclient.Client
	lastUsed    time.Time
}

type mcpCallOutcome struct {
	Content string
	IsError bool
}

func newClientPool(idleTTL time.Duration) *clientPool {
	p := &clientPool{
		sessions: make(map[string]*serverSession),
		idleTTL:  idleTTL,
		now:      time.Now,
		stopCh:   make(chan struct{}),
	}
	if idleTTL > 0 {
		go p.reapLoop(idleTTL)
	}
	return p
}

func (p *clientPool) reapLoop(idleTTL time.Duration) {
	interval := idleTTL / 2
	if interval < 30*time.Second {
		interval = 30 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-p.stopCh:
			return
		case <-ticker.C:
			p.evictIdle(p.now())
		}
	}
}

func (p *clientPool) tools(ctx context.Context, server serverConfig, creds credentials.Store) (out []toolDefinition, err error) {
	defer p.recoverServer(server, ctx, &err)
	if server.routeKey != "" && server.TimeoutSeconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(server.TimeoutSeconds)*time.Second)
		defer cancel()
	}
	sess, err := p.ensure(ctx, server, creds)
	if err != nil {
		return nil, err
	}
	if sess == nil || sess.client == nil {
		return nil, fmt.Errorf("mcp server %q: nil client", server.Name)
	}
	if server.routeKey != "" {
		sess.catalogMu.Lock()
		defer sess.catalogMu.Unlock()
		if sess.catalog != nil {
			return sess.catalog, nil
		}
	}
	result, err := sess.client.ListTools(ctx, mcplib.ListToolsRequest{})
	if err != nil {
		p.evict(p.poolKey(ctx, server))
		return nil, err
	}
	out = make([]toolDefinition, 0, len(result.Tools))
	prefix := server.toolPrefix()
	for _, tool := range result.Tools {
		if !server.allowsTool(tool.Name) {
			continue
		}
		out = append(out, toolDefinition{
			Server:       server.Name,
			ExposedName:  prefix + tool.Name,
			OriginalName: tool.Name,
			Description:  tool.Description,
			InputSchema:  toolInputSchema(tool),
		})
	}
	if server.routeKey != "" {
		sess.catalog = out
	}
	return out, nil
}

func (p *clientPool) call(ctx context.Context, server serverConfig, toolName string, input json.RawMessage, creds credentials.Store) (outcome mcpCallOutcome, err error) {
	defer p.recoverServer(server, ctx, &err)
	sess, err := p.ensure(ctx, server, creds)
	if err != nil {
		return mcpCallOutcome{}, err
	}
	if sess == nil || sess.client == nil {
		return mcpCallOutcome{}, fmt.Errorf("mcp server %q: nil client", server.Name)
	}
	if server.TimeoutSeconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(server.TimeoutSeconds)*time.Second)
		defer cancel()
	}
	args, err := decodeToolArguments(input)
	if err != nil {
		return mcpCallOutcome{}, err
	}
	result, err := sess.client.CallTool(ctx, mcplib.CallToolRequest{
		Params: mcplib.CallToolParams{
			Name:      toolName,
			Arguments: args,
			Meta:      callMetaFromBinds(ctx, server.Binds),
		},
	})
	if err != nil {
		p.evict(p.poolKey(ctx, server))
		return mcpCallOutcome{}, err
	}
	if result == nil {
		p.evict(p.poolKey(ctx, server))
		return mcpCallOutcome{}, fmt.Errorf("mcp server %q: nil CallTool result", server.Name)
	}
	return convertCallResult(result), nil
}

func (p *clientPool) recoverServer(server serverConfig, ctx context.Context, err *error) {
	if r := recover(); r != nil {
		p.evict(p.poolKey(ctx, server))
		if *err == nil {
			*err = fmt.Errorf("panic: %v", r)
		}
		slog.Error("mcp server panicked",
			"server", server.Name,
			"panic", r,
			"stack", string(debug.Stack()),
		)
	}
}

func (p *clientPool) poolKey(ctx context.Context, server serverConfig) string {
	if server.routeKey != "" {
		return "route\x00" + server.routeKey
	}
	if server.Global {
		return "global\x00" + server.Name
	}
	return rctx.WorkspaceFromContext(ctx) + "\x00" + server.Name
}

func (p *clientPool) ensure(ctx context.Context, server serverConfig, creds credentials.Store) (*serverSession, error) {
	fp := server.fingerprint()
	key := p.poolKey(ctx, server)

	p.mu.Lock()
	p.evictIdleLocked(p.now())
	if sess, ok := p.sessions[key]; ok && sess.fingerprint == fp && sess.client != nil {
		sess.lastUsed = p.now()
		p.mu.Unlock()
		return sess, nil
	}
	var stale *mcpclient.Client
	if sess, ok := p.sessions[key]; ok && sess.client != nil {
		stale = sess.client
		delete(p.sessions, key)
	}
	p.mu.Unlock()
	if stale != nil {
		stale.Close()
	}

	client, err := connectServer(ctx, server, creds)
	if err != nil {
		return nil, err
	}
	now := p.now()

	p.mu.Lock()
	defer p.mu.Unlock()
	p.evictIdleLocked(now)
	if sess, ok := p.sessions[key]; ok && sess.fingerprint == fp && sess.client != nil {
		client.Close()
		sess.lastUsed = now
		return sess, nil
	}
	if sess, ok := p.sessions[key]; ok && sess.client != nil {
		sess.client.Close()
	}
	p.sessions[key] = &serverSession{fingerprint: fp, client: client, lastUsed: now}
	return p.sessions[key], nil
}

func (p *clientPool) evict(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if sess, ok := p.sessions[key]; ok && sess.client != nil {
		sess.client.Close()
	}
	delete(p.sessions, key)
}

func (p *clientPool) evictIdle(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.evictIdleLocked(now)
}

func (p *clientPool) evictIdleLocked(now time.Time) {
	if p.idleTTL <= 0 {
		return
	}
	for key, sess := range p.sessions {
		if now.Sub(sess.lastUsed) < p.idleTTL {
			continue
		}
		if sess.client != nil {
			sess.client.Close()
		}
		delete(p.sessions, key)
		slog.Debug("mcp connection closed idle", "pool_key", key, "idle", now.Sub(sess.lastUsed))
	}
}

func connectServer(ctx context.Context, server serverConfig, creds credentials.Store) (*mcpclient.Client, error) {
	scope := credentialScope(server.Name)
	env, err := resolveEnv(ctx, scope, server.Env, creds)
	if err != nil {
		return nil, fmt.Errorf("mcp server %q: %w", server.Name, err)
	}
	bindEnv, err := envFromBinds(ctx, server.Binds)
	if err != nil {
		return nil, fmt.Errorf("mcp server %q: %w", server.Name, err)
	}
	env = append(env, bindEnv...)
	var client *mcpclient.Client
	switch {
	case server.URL != "":
		url, err := resolveEnvValue(ctx, scope, server.URL, creds)
		if err != nil {
			return nil, fmt.Errorf("mcp server %q url: %w", server.Name, err)
		}
		headers, err := resolveStringMap(ctx, scope, server.Headers, creds)
		if err != nil {
			return nil, fmt.Errorf("mcp server %q headers: %w", server.Name, err)
		}
		url = strings.TrimSpace(url)
		if url == "" {
			return nil, fmt.Errorf("mcp server %q url is empty after resolving credentials", server.Name)
		}
		client, err = connectURL(url, server.Type, headers, server.Binds)
	case server.Command != "":
		client, err = mcpclient.NewStdioMCPClient(server.Command, env, server.Args...)
	default:
		return nil, fmt.Errorf("mcp server %q has no command or url", server.Name)
	}
	if err != nil {
		return nil, fmt.Errorf("mcp server %q connect: %w", server.Name, err)
	}
	if client == nil {
		return nil, fmt.Errorf("mcp server %q connect: nil client", server.Name)
	}
	if err := initializeClient(ctx, client); err != nil {
		client.Close()
		return nil, fmt.Errorf("mcp server %q initialize: %w", server.Name, err)
	}
	return client, nil
}

func connectURL(rawURL, typ string, staticHeaders map[string]string, binds []bindConfig) (*mcpclient.Client, error) {
	endpoint, httpClient, err := prepareEndpoint(rawURL)
	if err != nil {
		return nil, err
	}
	headerFn := mergeHeaderFunc(staticHeaders, binds)
	switch strings.ToLower(typ) {
	case "sse":
		return mcpclient.NewSSEMCPClient(endpoint, sseClientOptions(headerFn, httpClient)...)
	case "http", "streamable", "streamable-http", "streamable_http":
		return mcpclient.NewStreamableHttpClient(endpoint, streamableClientOptions(headerFn, httpClient)...)
	case "":
		if client, err := mcpclient.NewStreamableHttpClient(endpoint, streamableClientOptions(headerFn, httpClient)...); err == nil && client != nil {
			return client, nil
		}
		client, err := mcpclient.NewSSEMCPClient(endpoint, sseClientOptions(headerFn, httpClient)...)
		if err != nil {
			return nil, err
		}
		if client == nil {
			return nil, fmt.Errorf("mcp SSE client is nil")
		}
		return client, nil
	default:
		return nil, fmt.Errorf("unsupported mcp transport type %q", typ)
	}
}

func sseClientOptions(headerFn transport.HTTPHeaderFunc, httpClient *http.Client) []transport.ClientOption {
	opts := []transport.ClientOption{mcpclient.WithHeaderFunc(headerFn)}
	if httpClient != nil {
		opts = append(opts, mcpclient.WithHTTPClient(httpClient))
	}
	return opts
}

func streamableClientOptions(headerFn transport.HTTPHeaderFunc, httpClient *http.Client) []transport.StreamableHTTPCOption {
	opts := []transport.StreamableHTTPCOption{transport.WithHTTPHeaderFunc(headerFn)}
	if httpClient != nil {
		opts = append(opts, transport.WithHTTPBasicClient(httpClient))
	}
	return opts
}

func initializeClient(ctx context.Context, client *mcpclient.Client) error {
	if client == nil {
		return fmt.Errorf("mcp client is nil")
	}
	if err := client.Start(ctx); err != nil {
		return err
	}
	_, err := client.Initialize(ctx, mcplib.InitializeRequest{
		Params: mcplib.InitializeParams{
			ProtocolVersion: mcplib.LATEST_PROTOCOL_VERSION,
			ClientInfo: mcplib.Implementation{
				Name:    "agentkit",
				Version: "dev",
			},
		},
	})
	return err
}

func resolveEnv(ctx context.Context, scope string, env map[string]string, creds credentials.Store) ([]string, error) {
	if len(env) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(env))
	for key, value := range env {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		resolved, err := resolveEnvValue(ctx, scope, value, creds)
		if err != nil {
			return nil, fmt.Errorf("env %s: %w", key, err)
		}
		out = append(out, key+"="+resolved)
	}
	return out, nil
}

func resolveEnvValue(ctx context.Context, scope string, value string, creds credentials.Store) (string, error) {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "env:") {
		if creds == nil {
			return "", fmt.Errorf("credential %q requires credentials dependency", value)
		}
		secret, err := creds.Resolve(ctx, scope, value)
		if err != nil {
			return "", err
		}
		return secret.Value, nil
	}
	return value, nil
}

func resolveStringMap(ctx context.Context, scope string, values map[string]string, creds credentials.Store) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		resolved, err := resolveEnvValue(ctx, scope, value, creds)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		out[key] = resolved
	}
	return out, nil
}

func mergeHeaderFunc(static map[string]string, binds []bindConfig) func(context.Context) map[string]string {
	bindFn := headerBindFunc(binds)
	return func(ctx context.Context) map[string]string {
		var out map[string]string
		if len(static) > 0 {
			out = make(map[string]string, len(static))
			for k, v := range static {
				out[k] = v
			}
		}
		if bound := bindFn(ctx); bound != nil {
			if out == nil {
				out = make(map[string]string, len(bound))
			}
			for k, v := range bound {
				out[k] = v
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
}

func decodeToolArguments(input json.RawMessage) (map[string]any, error) {
	if len(input) == 0 {
		return map[string]any{}, nil
	}
	var args map[string]any
	if err := json.Unmarshal(input, &args); err != nil {
		return nil, fmt.Errorf("invalid tool input: %w", err)
	}
	if args == nil {
		return map[string]any{}, nil
	}
	return args, nil
}

func toolInputSchema(tool mcplib.Tool) json.RawMessage {
	if len(tool.RawInputSchema) > 0 {
		return append(json.RawMessage(nil), tool.RawInputSchema...)
	}
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		return json.RawMessage(`{"type":"object"}`)
	}
	return raw
}

func convertCallResult(result *mcplib.CallToolResult) mcpCallOutcome {
	if result == nil {
		return mcpCallOutcome{Content: "mcp tool returned no result", IsError: true}
	}
	out := mcpCallOutcome{IsError: result.IsError}
	var b strings.Builder
	appendMCPText := func(text string) {
		if text == "" {
			return
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(text)
	}
	for _, content := range result.Content {
		switch c := content.(type) {
		case mcplib.TextContent:
			appendMCPText(c.Text)
		case mcplib.ImageContent:
			appendMCPText(fmt.Sprintf("[image %s]", c.MIMEType))
		case mcplib.AudioContent:
			appendMCPText(fmt.Sprintf("[audio %s]", c.MIMEType))
		case mcplib.EmbeddedResource:
			if encoded, err := json.Marshal(c); err == nil {
				appendMCPText(string(encoded))
			}
		default:
			if encoded, err := json.Marshal(c); err == nil {
				appendMCPText(string(encoded))
			}
		}
	}
	if result.StructuredContent != nil {
		if encoded, err := json.Marshal(result.StructuredContent); err == nil {
			appendMCPText(string(encoded))
		}
	}
	out.Content = b.String()
	return out
}

func slogWarnMCPFile(path string, err error) {
	slog.Warn("mcp config ignored", "path", path, "error", err)
}

func slogWarnMCPServer(name string, err error) {
	slog.Warn("mcp server tools unavailable", "server", name, "error", err)
}
