package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lengzhao/agentkit"
	capacp "github.com/lengzhao/agentkit/cap/acp"
	"github.com/lengzhao/agentkit/cap/credentials"
	"github.com/lengzhao/agentkit/cap/filesystem"
	captelemetry "github.com/lengzhao/agentkit/cap/telemetry"
	"github.com/lengzhao/agentkit/cap/workspace"
)

const defaultGlobalMCPFile = "global:mcp.json"
const defaultLocalMCPFile = "local:mcp.json"

const defaultMCPIdleTimeout = 5 * time.Minute

type MCPConfig struct {
	// Files are MCP config paths in precedence order; first file wins for duplicate server names.
	// When omitted, defaults to global:mcp.json only; set EnableLocal to also load local:mcp.json.
	Files []string `json:"files,omitempty"`
	// EnableLocal allows per-tenant/project local:mcp.json and /mcp add writes. Off by default.
	EnableLocal bool `json:"enableLocal,omitempty"`
	// IdleTimeoutSeconds closes pooled MCP connections after this many seconds without
	// use. Omitted defaults to 300; set to 0 to disable idle eviction.
	IdleTimeoutSeconds *int `json:"idleTimeoutSeconds,omitempty"`
}

// SetDefaults implements pluginkit.Defaulter.
func (c *MCPConfig) SetDefaults() {
	if len(c.Files) == 0 {
		if c.EnableLocal {
			c.Files = []string{defaultLocalMCPFile, defaultGlobalMCPFile}
		} else {
			c.Files = []string{defaultGlobalMCPFile}
		}
	}
}

type MCPDeps struct {
	// SessionMCP supplies HTTP MCP servers for the current route, taking precedence over file configuration.
	SessionMCP capacp.SessionMCPProvider `json:"sessionMCP,omitempty"`
	// FS reads/writes mcp.json files (scope prefixes allowed).
	FS          filesystem.Service   `json:"fs"`
	Credentials credentials.Store    `json:"credentials,omitempty"`
	Telemetry   captelemetry.Toolkit `json:"telemetry"`
}

type mcpProvider struct {
	sessionMCP capacp.SessionMCPProvider

	files       []string
	enableLocal bool
	fs          filesystem.Service
	credentials credentials.Store
	telemetry   captelemetry.Toolkit
	pool        *clientPool

	mu      sync.RWMutex
	loaded  bool
	servers []serverConfig
	defs    []toolDefinition
}

type mcpTool struct {
	def         toolDefinition
	provider    *mcpProvider
	routeServer *serverConfig
}

// NewMCP registers tool/mcp: Load mcpServers JSON and expose MCP tools as dynamic model-visible tools.
//
// Best practices:
//   - Shared servers belong in global:mcp.json; per-project servers need enableLocal and local:mcp.json.
//   - Mount via tools/runtime deps.dynamicTools, not deps.tools, because definitions are discovered at runtime.
//   - Server configs and their tool lists are loaded once and cached; run the "mcp" command to reload mcp.json and rediscover tools after editing it or restarting a server.
//   - Pooled connections are closed after idleTimeoutSeconds (default 300) without use; the next call reconnects.
func NewMCP(cfg MCPConfig, deps MCPDeps) (agentkit.ToolProvider, error) {
	if deps.FS == nil {
		return nil, fmt.Errorf("tool/mcp requires fs")
	}
	if deps.Telemetry == nil {
		return nil, fmt.Errorf("tool/mcp requires telemetry dependency")
	}
	files := resolveMCPFiles(cfg)
	return &mcpProvider{
		sessionMCP:  deps.SessionMCP,
		files:       files,
		enableLocal: cfg.EnableLocal,
		fs:          deps.FS,
		credentials: deps.Credentials,
		telemetry:   deps.Telemetry,
		pool:        newClientPool(idleTimeoutFromConfig(cfg.IdleTimeoutSeconds)),
	}, nil
}

func resolveMCPFiles(cfg MCPConfig) []string {
	files := cfg.Files
	if len(files) == 0 {
		if cfg.EnableLocal {
			return []string{defaultLocalMCPFile, defaultGlobalMCPFile}
		}
		return []string{defaultGlobalMCPFile}
	}
	if !cfg.EnableLocal {
		return filterGlobalMCPFiles(files)
	}
	return files
}

func filterGlobalMCPFiles(files []string) []string {
	out := make([]string, 0, len(files))
	for _, rel := range files {
		rel = strings.TrimSpace(rel)
		if rel == "" {
			continue
		}
		scope, _, scoped := workspace.ParseScoped(rel)
		if scoped {
			if scope == workspace.ScopeGlobal {
				out = append(out, rel)
			}
			continue
		}
		// Explicit absolute paths are always honored (tests, one-off config).
		if filepath.IsAbs(rel) {
			out = append(out, rel)
		}
	}
	return out
}

func idleTimeoutFromConfig(seconds *int) time.Duration {
	if seconds == nil {
		return defaultMCPIdleTimeout
	}
	if *seconds <= 0 {
		return 0
	}
	return time.Duration(*seconds) * time.Second
}

func (p *mcpProvider) ListTools(ctx context.Context) ([]agentkit.Tool, error) {
	servers, err := p.routeServers(ctx)
	if err != nil {
		return nil, err
	}
	if len(servers) == 0 {
		_, defs, err := p.cached(ctx)
		if err != nil {
			return nil, err
		}
		return p.wrapTools(defs, nil), nil
	}
	var out []agentkit.Tool
	for _, server := range servers {
		defs, err := p.pool.tools(ctx, server, nil)
		if err != nil {
			return nil, fmt.Errorf("MCP discovery: %w", err)
		}
		out = append(out, p.wrapTools(defs, &server)...)
	}
	return out, nil
}

func (p *mcpProvider) wrapTools(defs []toolDefinition, server *serverConfig) []agentkit.Tool {
	out := make([]agentkit.Tool, 0, len(defs))
	for _, def := range defs {
		out = append(out, &mcpTool{def: def, provider: p, routeServer: server})
	}
	return out
}

// cached returns the last loaded server configs and tool definitions,
// loading them once on first use. They are not re-read from disk, nor
// re-discovered over the wire from each MCP server, again until reload runs
// (via the "mcp" command), so repeated ListTools calls don't pay for a
// config read plus a live ListTools RPC per server on every turn.
func (p *mcpProvider) cached(ctx context.Context) ([]serverConfig, []toolDefinition, error) {
	p.mu.RLock()
	loaded := p.loaded
	servers, defs := p.servers, p.defs
	p.mu.RUnlock()
	if loaded {
		return servers, defs, nil
	}
	return p.reload(ctx)
}

// reload re-reads every mcp.json file from disk and re-queries each
// configured server's tool list, then replaces the cache. It backs the
// "mcp -u" command.
func (p *mcpProvider) reload(ctx context.Context) ([]serverConfig, []toolDefinition, error) {
	servers, err := p.loadServers(ctx)
	if err != nil {
		_, endObservation := p.telemetry.BeginObservation(ctx, captelemetry.ObservationMeta{
			Name: "mcp.init",
			Kind: captelemetry.KindSpan,
		})
		endObservation(captelemetry.ObservationEnd{Err: err})
		return nil, nil, err
	}
	if len(servers) == 0 {
		p.mu.Lock()
		p.servers = nil
		p.defs = nil
		p.loaded = true
		p.mu.Unlock()
		return nil, nil, nil
	}

	ctx, endObservation := p.telemetry.BeginObservation(ctx, captelemetry.ObservationMeta{
		Name: "mcp.init",
		Kind: captelemetry.KindSpan,
	})
	var observationEnd captelemetry.ObservationEnd
	defer func() {
		endObservation(observationEnd)
	}()

	defs, err := p.discoverTools(ctx, servers)
	if err != nil {
		observationEnd.Err = err
		return nil, nil, err
	}
	p.mu.Lock()
	p.servers = servers
	p.defs = defs
	p.loaded = true
	p.mu.Unlock()
	observationEnd.Output = fmt.Sprintf("%d server(s), %d tool(s)", len(servers), len(defs))
	return servers, defs, nil
}

func (p *mcpProvider) discoverTools(ctx context.Context, servers []serverConfig) ([]toolDefinition, error) {
	var defs []toolDefinition
	for _, server := range servers {
		tools, err := p.pool.tools(ctx, server, p.credentials)
		if err != nil {
			slogWarnMCPServer(server.Name, err)
			continue
		}
		defs = append(defs, tools...)
	}
	return defs, nil
}

func (p *mcpProvider) addServer(ctx context.Context, name string, raw []byte, global bool) (string, error) {
	if !global && !p.enableLocal {
		return "", fmt.Errorf("local mcp is disabled; use /mcp add -g or set enableLocal")
	}
	cfg, err := parseServerJSON(name, "command:add", raw)
	if err != nil {
		return "", err
	}

	scope := workspace.ScopeLocal
	if global {
		scope = workspace.ScopeGlobal
	}
	target, err := workspace.FirstScoped(p.files, scope)
	if err != nil {
		return "", err
	}
	prev, err := p.fs.Read(ctx, target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read %s: %w", target, err)
	}
	var prevBytes []byte
	if err == nil {
		prevBytes = append([]byte(nil), prev...)
	}
	merged, err := upsertMCPJSON(prevBytes, name, raw)
	if err != nil {
		return "", err
	}
	if err := p.fs.Write(ctx, target, merged); err != nil {
		return "", fmt.Errorf("write %s: %w", target, err)
	}

	tools, err := p.pool.tools(ctx, cfg, p.credentials)
	if err != nil {
		if hints := formatEnvAddHintsForServer(ctx, cfg, p.credentials); hints != "" {
			return "", fmt.Errorf("mcp server %q probe failed: %w\n\n%s", name, err, hints)
		}
		_ = p.fs.Write(ctx, target, prevBytes)
		_, _, _ = p.reload(ctx)
		return "", fmt.Errorf("mcp server %q probe failed: %w", name, err)
	}
	if _, defs, err := p.reload(ctx); err != nil {
		_ = p.fs.Write(ctx, target, prevBytes)
		_, _, _ = p.reload(ctx)
		return "", err
	} else if !serverToolsPresent(defs, name, len(tools)) {
		_ = p.fs.Write(ctx, target, prevBytes)
		_, _, _ = p.reload(ctx)
		return "", fmt.Errorf("mcp server %q failed validation after reload", name)
	}
	return fmt.Sprintf("mcp: wrote %s to %s (%d tools), verified", name, target, len(tools)), nil
}

func serverToolsPresent(defs []toolDefinition, server string, want int) bool {
	count := 0
	for _, def := range defs {
		if def.Server == server {
			count++
		}
	}
	return count == want
}

func (p *mcpProvider) statusWithHelp(ctx context.Context) (string, error) {
	servers, defs, err := p.cached(ctx)
	if err != nil {
		return "", err
	}
	body := formatMCPStatus(defs) + formatMCPToolCatalog(defs) + formatMCPCredentialStatus(ctx, servers, p.credentials) + "\n\n" + mcpHelp()
	return body, nil
}

func formatMCPStatus(defs []toolDefinition) string {
	if len(defs) == 0 {
		return "mcp: 0 tools loaded"
	}
	counts := make(map[string]int)
	var order []string
	for _, def := range defs {
		if _, ok := counts[def.Server]; !ok {
			order = append(order, def.Server)
		}
		counts[def.Server]++
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		parts = append(parts, fmt.Sprintf("%s (%d tools)", name, counts[name]))
	}
	return fmt.Sprintf("mcp: %d tool(s) from %d server(s): %s", len(defs), len(order), strings.Join(parts, ", "))
}

func formatMCPToolCatalog(defs []toolDefinition) string {
	if len(defs) == 0 {
		return ""
	}
	byServer := make(map[string][]string)
	var order []string
	for _, def := range defs {
		if _, ok := byServer[def.Server]; !ok {
			order = append(order, def.Server)
		}
		byServer[def.Server] = append(byServer[def.Server], def.ExposedName)
	}
	var b strings.Builder
	b.WriteString("\n\nTools (model-visible names):\n")
	for _, server := range order {
		names := byServer[server]
		sort.Strings(names)
		fmt.Fprintf(&b, "\n%s (%d):\n", server, len(names))
		for _, name := range names {
			b.WriteString("  ")
			b.WriteString(name)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func mcpHelp() string {
	return `Usage:
  /mcp                         show status, tool names, env scopes/keys, and help
  /mcp list                    same tool name listing as /mcp (no credential block)
  /mcp add [-g] <name> <json>  write server to mcp.json, probe, reload, and verify
  /mcp -u                      reload mcp.json and rediscover tools

JSON format matches one mcpServers entry, e.g.:
  {"command":"npx","args":["-y","@modelcontextprotocol/server-filesystem","/path"]}
  {"url":"http://127.0.0.1:8080/mcp","type":"sse"}
  {"url":"unix:///tmp/mcp.sock:/mcp","type":"streamable-http"}
  {"url":"http://127.0.0.1:8080/mcp","bind":{"X-User-Id":{"from":"ctx:user_id","in":"header"}}}

Notes:
  add writes to local mcp.json by default; -g writes to global:mcp.json
  when enableLocal is off, only -g is allowed
  See docs/guides/tools.zh.md for full mcp.json format`
}

func (p *mcpProvider) callTool(ctx context.Context, exposedName string, input json.RawMessage) (mcpCallOutcome, error) {
	exposedName = strings.TrimSpace(exposedName)
	if exposedName == "" {
		return mcpCallOutcome{}, fmt.Errorf("mcp tool name is required")
	}
	servers, _, err := p.cached(ctx)
	if err != nil {
		return mcpCallOutcome{}, err
	}
	for _, server := range servers {
		prefix := server.toolPrefix()
		if !strings.HasPrefix(exposedName, prefix) {
			continue
		}
		original := strings.TrimPrefix(exposedName, prefix)
		if original == "" {
			continue
		}
		if !server.allowsTool(original) {
			continue
		}
		return p.pool.call(ctx, server, original, input, p.credentials)
	}
	return mcpCallOutcome{}, fmt.Errorf("unknown mcp tool %q", exposedName)
}

func (p *mcpProvider) loadServers(ctx context.Context) ([]serverConfig, error) {
	seen := make(map[string]struct{})
	var out []serverConfig
	for _, rel := range p.files {
		scope, _, scoped := workspace.ParseScoped(rel)
		fromGlobal := scoped && scope == workspace.ScopeGlobal
		raw, err := p.fs.Read(ctx, rel)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			slogWarnMCPFile(rel, err)
			continue
		}
		servers, err := parseConfigFile(rel, raw)
		if err != nil {
			slogWarnMCPFile(rel, err)
			continue
		}
		for _, server := range servers {
			if _, ok := seen[server.Name]; ok {
				continue
			}
			seen[server.Name] = struct{}{}
			server.Global = fromGlobal
			out = append(out, server)
		}
	}
	return out, nil
}

// Commands contributes the "mcp" slash command that forces a reload.
func (p *mcpProvider) Commands() []agentkit.Command {
	return []agentkit.Command{&mcpSyncCommand{provider: p}}
}

type mcpSyncCommand struct {
	provider *mcpProvider
}

func (c *mcpSyncCommand) Name() string  { return "mcp" }
func (c *mcpSyncCommand) Alias() string { return "" }
func (c *mcpSyncCommand) Description() string {
	return "Show MCP tools, add a server from JSON, or reload mcp.json with -u"
}

func (c *mcpSyncCommand) SanitizeArgsForLog(args string) string {
	return agentkit.RedactSlashAddNamePayload(args)
}

func (c *mcpSyncCommand) CommandExec(ctx context.Context, args string) (string, error) {
	update, rest := peelUpdateFlag(strings.Fields(strings.TrimSpace(args)))
	switch {
	case update:
		_, defs, err := c.provider.reload(ctx)
		if err != nil {
			return "", err
		}
		return summarizeMCPTools(defs) + formatMCPToolCatalog(defs), nil
	case len(rest) >= 1 && rest[0] == "list":
		_, defs, err := c.provider.cached(ctx)
		if err != nil {
			return "", err
		}
		return formatMCPStatus(defs) + formatMCPToolCatalog(defs), nil
	case len(rest) >= 1 && rest[0] == "add":
		global, addRest := agentkit.PeelGlobalFlag(rest[1:])
		if len(addRest) < 2 {
			return "", fmt.Errorf("usage: /mcp add [-g] <name> <json>")
		}
		name := strings.TrimSpace(addRest[0])
		if name == "" {
			return "", fmt.Errorf("server name is required")
		}
		return c.provider.addServer(ctx, name, []byte(strings.Join(addRest[1:], " ")), global)
	case len(rest) == 0:
		return c.provider.statusWithHelp(ctx)
	default:
		return "", fmt.Errorf("usage: /mcp | /mcp list | /mcp add [-g] <name> <json> | /mcp -u")
	}
}

func peelUpdateFlag(args []string) (update bool, rest []string) {
	for _, arg := range args {
		switch arg {
		case "-u", "--update":
			update = true
		default:
			rest = append(rest, arg)
		}
	}
	return update, rest
}

func summarizeMCPTools(defs []toolDefinition) string {
	if len(defs) == 0 {
		return "mcp: reloaded, 0 tools discovered"
	}
	counts := make(map[string]int)
	var order []string
	for _, def := range defs {
		if _, ok := counts[def.Server]; !ok {
			order = append(order, def.Server)
		}
		counts[def.Server]++
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		parts = append(parts, fmt.Sprintf("%s (%d tools)", name, counts[name]))
	}
	return fmt.Sprintf("mcp: reloaded %d tool(s) from %d server(s): %s", len(defs), len(order), strings.Join(parts, ", "))
}

var _ agentkit.CommandProvider = (*mcpProvider)(nil)

func (t *mcpTool) Name() string { return t.def.ExposedName }

func (t *mcpTool) Description() string {
	if t.def.Description != "" {
		return t.def.Description
	}
	return "MCP tool " + t.def.OriginalName + " from server " + t.def.Server
}

func (t *mcpTool) InputSchema() agentkit.JSONSchema {
	if len(t.def.InputSchema) == 0 {
		return agentkit.JSONSchema{Type: "object"}
	}
	var raw map[string]any
	if err := json.Unmarshal(t.def.InputSchema, &raw); err != nil {
		return agentkit.JSONSchema{Type: "object"}
	}
	return agentkit.JSONSchema{Raw: raw}
}

func (t *mcpTool) Call(ctx context.Context, input json.RawMessage) (string, error) {
	servers, err := t.provider.routeServers(ctx)
	if err != nil {
		return "", err
	}
	var result mcpCallOutcome
	if t.routeServer != nil {
		if !slices.ContainsFunc(servers, func(s serverConfig) bool {
			return s.routeKey == t.routeServer.routeKey && s.fingerprint() == t.routeServer.fingerprint()
		}) {
			return "", fmt.Errorf("MCP tool does not belong to this platform instance")
		}
		result, err = t.provider.pool.call(ctx, *t.routeServer, t.def.OriginalName, input, nil)
	} else {
		if len(servers) > 0 {
			return "", fmt.Errorf("file-backed MCP tool unavailable on this route")
		}
		result, err = t.provider.callTool(ctx, t.def.ExposedName, input)
	}
	if err != nil {
		return err.Error(), err
	}
	if result.IsError {
		message := strings.TrimSpace(result.Content)
		if message == "" {
			message = "server returned isError=true without diagnostic content"
		}
		return result.Content, fmt.Errorf("mcp tool %q failed: %s", t.def.ExposedName, message)
	}
	return result.Content, nil
}
