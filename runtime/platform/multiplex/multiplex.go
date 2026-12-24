package multiplex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/lengzhao/agentkit"
	capacp "github.com/lengzhao/agentkit/cap/acp"
	"github.com/lengzhao/agentkit/runtime/platform/common"
	"github.com/lengzhao/agentkit/runtime/rctx"
	"github.com/lengzhao/pluginkit/build"
)

type Config struct{}

type Deps struct {
	Platforms []agentkit.Platform `json:"platforms"`
}

type Platform struct {
	platforms map[string]agentkit.Platform
	inbox     chan incoming
	active    map[string]bool
	startOnce sync.Once
	mu        sync.Mutex
}

type incoming struct {
	id    string
	event agentkit.MessageEvent
	err   error
}

// New registers platform/multiplex: Merge several platforms into one Runner entrypoint.
//
// Best practices:
//   - Raise runner.maxConcurrentTurns if the merged platforms should make progress in parallel.
func New(cfg Config, deps Deps) (agentkit.Platform, error) {
	if len(deps.Platforms) == 0 {
		return nil, fmt.Errorf("multiplex requires at least one platform")
	}
	platforms, err := assignPlatformIDs(deps.Platforms)
	if err != nil {
		return nil, err
	}
	m := &Platform{inbox: make(chan incoming, len(platforms))}
	m.setPlatforms(platforms)
	return m, nil
}

// SetContributions runs before startup. Match only injected leaves, never
// contribution order: PluginKit may prune or reorder dependencies.
func (m *Platform) SetContributions(instances []build.TypedInstance[agentkit.Platform]) error {
	names := make(map[agentkit.Platform]string, len(instances))
	for _, inst := range instances {
		if inst.Value == nil || !reflect.ValueOf(inst.Value).Comparable() {
			continue
		}
		if _, exists := names[inst.Value]; exists {
			names[inst.Value] = ""
			continue
		}
		names[inst.Value] = inst.ID
	}
	platforms := make(map[string]agentkit.Platform, len(m.platforms))
	for fallback, leaf := range m.platforms {
		if !reflect.ValueOf(leaf).Comparable() {
			return fmt.Errorf("multiplex: cannot identify platform %q", fallback)
		}
		name, ok := names[leaf]
		if !ok {
			return fmt.Errorf("multiplex: no PluginKit instance for %q", fallback)
		}
		if name == "" {
			return fmt.Errorf("multiplex: ambiguous PluginKit instance for %q", fallback)
		}
		id := strings.TrimPrefix(name, "platform.")
		// Anonymous inline dependencies have positional graph paths, not stable names.
		if strings.Contains(name, "[") {
			id = fallback
		}
		if id == "" || strings.ContainsAny(id, `:/\`) || strings.ContainsFunc(id, unicode.IsSpace) {
			return fmt.Errorf("multiplex: invalid platform instance %q", name)
		}
		if _, exists := platforms[id]; exists {
			return fmt.Errorf("multiplex: duplicate platform instance %q", id)
		}
		platforms[id] = leaf
	}
	m.setPlatforms(platforms)
	return nil
}

func (m *Platform) setPlatforms(platforms map[string]agentkit.Platform) {
	m.platforms = platforms
	m.active = make(map[string]bool, len(platforms))
	for id, leaf := range platforms {
		m.active[id] = true
		if setter, ok := leaf.(agentkit.PlatformInstanceSetter); ok {
			setter.SetPlatformInstance(id)
		}
	}
}

func assignPlatformIDs(platforms []agentkit.Platform) (map[string]agentkit.Platform, error) {
	out := make(map[string]agentkit.Platform, len(platforms))
	used := make(map[string]struct{}, len(platforms))
	for i, p := range platforms {
		if p == nil {
			return nil, fmt.Errorf("platforms[%d] is nil", i)
		}
		base, err := leafPlatformID(p, i)
		if err != nil {
			return nil, err
		}
		id := uniquePlatformKey(base, i, used)
		used[id] = struct{}{}
		out[id] = p
	}
	return out, nil
}

func leafPlatformID(p agentkit.Platform, index int) (string, error) {
	ider, ok := p.(agentkit.PlatformIdentifier)
	if !ok {
		return "", fmt.Errorf("platforms[%d] does not implement PlatformIdentifier", index)
	}
	id := ider.PlatformID()
	if id == "" {
		return "", fmt.Errorf("platforms[%d] has empty PlatformID", index)
	}
	return id, nil
}

func uniquePlatformKey(base string, index int, used map[string]struct{}) string {
	if _, exists := used[base]; !exists {
		return base
	}
	for n := index; ; n++ {
		candidate := base + strconv.Itoa(n)
		if _, exists := used[candidate]; !exists {
			return candidate
		}
	}
}

func (m *Platform) Receive(ctx context.Context) (agentkit.MessageEvent, error) {
	m.startOnce.Do(func() {
		ids := make([]string, 0, len(m.platforms))
		for id := range m.platforms {
			ids = append(ids, id)
		}
		slog.Info("multiplex: platforms started", "platforms", ids)
		for id, p := range m.platforms {
			go m.readPlatform(ctx, id, p)
		}
	})

	for {
		select {
		case <-ctx.Done():
			return agentkit.MessageEvent{}, ctx.Err()
		case msg := <-m.inbox:
			if msg.err != nil {
				if errors.Is(msg.err, io.EOF) {
					m.markInactive(msg.id)
					if m.allInactive() {
						return agentkit.MessageEvent{}, io.EOF
					}
					continue
				}
				return agentkit.MessageEvent{}, msg.err
			}
			return msg.event, nil
		}
	}
}

func (m *Platform) readPlatform(ctx context.Context, id string, p agentkit.Platform) {
	for {
		event, err := p.Receive(ctx)
		if err != nil {
			select {
			case m.inbox <- incoming{id: id, err: err}:
			case <-ctx.Done():
			}
			return
		}
		event.Envelope.Route.Instance = id
		if event.Envelope.Route.Platform == "" {
			event.Envelope.Route.Platform = p.(agentkit.PlatformIdentifier).PlatformID()
		}
		select {
		case m.inbox <- incoming{id: id, event: event}:
		case <-ctx.Done():
			common.ReleaseInboundUploads(event)
			return
		}
	}
}

func (m *Platform) Send(ctx context.Context, out agentkit.OutboundEvent) error {
	if err := out.RequireDestination(); err != nil {
		return err
	}
	destination := out.Route.DestinationID()

	p, ok := m.platforms[destination]
	if !ok {
		return fmt.Errorf("unknown platform %q", destination)
	}
	route, err := rctx.RouteForPlatform(out.Route, p.(agentkit.PlatformIdentifier).PlatformID())
	if err != nil {
		return err
	}
	out.Route = route
	return p.Send(ctx, out)
}

func (m *Platform) markInactive(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active[id] = false
}

func (m *Platform) isActive(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active[id]
}

func (m *Platform) allInactive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ok := range m.active {
		if ok {
			return false
		}
	}
	return true
}

// SessionMCPServers delegates to the leaf that owns the current turn.
func (m *Platform) SessionMCPServers(ctx context.Context) ([]capacp.SessionMCPServer, error) {
	route := rctx.RouteRefFromContext(ctx)
	if route.Platform == "" && route.Instance == "" {
		return nil, nil
	}
	leaf, ok := m.platforms[route.DestinationID()]
	if !ok || leaf.(agentkit.PlatformIdentifier).PlatformID() != route.Platform {
		return nil, fmt.Errorf("multiplex: invalid MCP source route")
	}
	provider, ok := leaf.(capacp.SessionMCPProvider)
	if !ok {
		return nil, nil
	}
	return provider.SessionMCPServers(ctx)
}

func (m *Platform) SessionInstructions(ctx context.Context) (string, error) {
	route := rctx.RouteRefFromContext(ctx)
	leaf, ok := m.platforms[route.DestinationID()]
	if !ok || leaf.(agentkit.PlatformIdentifier).PlatformID() != route.Platform {
		return "", fmt.Errorf("multiplex: invalid session source route")
	}
	if provider, ok := leaf.(capacp.SessionInitializer); ok {
		return provider.SessionInstructions(ctx)
	}
	return "", nil
}
