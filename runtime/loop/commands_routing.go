package loop

import (
	"context"
	"strings"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/cap/workspace"
	"github.com/lengzhao/agentkit/runtime/rctx"
	"github.com/lengzhao/agentkit/runtime/session/sessbind"
)

type catalogRoutingDeps struct {
	store        agentkit.SessionStore
	defaultAgent agentkit.AgentID
	workspace    workspace.Service
}

func parseCatalogSlashArgs(args string) (global bool, payload string, rest []string) {
	fields := strings.Fields(strings.TrimSpace(args))
	global, rest = agentkit.PeelGlobalFlag(fields)
	payload = strings.TrimSpace(strings.Join(rest, " "))
	return global, payload, rest
}

func resolveCatalogSessionID(ctx context.Context, store agentkit.SessionStore) (agentkit.SessionID, error) {
	// Mirror runner.resolveConversation so a session bind written by a command
	// is read back by the next turn: an explicit active-session switch (/new)
	// wins, otherwise the turn conversation, which callers such as a gateway
	// with its own logical session id may set apart from the delivery route.
	entry := rctx.ActiveEntryKeyFromContext(ctx)
	conversation := rctx.SessionIDFromContext(ctx)
	if entry != "" && store != nil {
		if activeStore, ok := store.(agentkit.ActiveSessionStore); ok {
			active, err := activeStore.ActiveSession(ctx, entry)
			if err != nil {
				return "", err
			}
			if active != "" && active != entry {
				return active, nil
			}
		}
	}
	if conversation != "" {
		return conversation, nil
	}
	return entry, nil
}

// resolveCatalogAgentRouting matches runner inbound resolution (without per-message agent_id).
func resolveCatalogAgentRouting(ctx context.Context, deps catalogRoutingDeps) (effective, sessionBind, channelBind, globalBind, loopDefault agentkit.AgentID, err error) {
	loopDefault = deps.defaultAgent
	sessionID, err := resolveCatalogSessionID(ctx, deps.store)
	if err != nil {
		return "", "", "", "", loopDefault, err
	}
	entryKey := rctx.ChannelEntryKeyFromContext(ctx)
	if entryKey == "" {
		entryKey = sessionID
	}
	effective, sessionBind, channelBind, globalBind, err = sessbind.ResolveAgentID(ctx, deps.store, deps.workspace, sessionID, entryKey, "")
	if err != nil {
		return "", "", "", "", loopDefault, err
	}
	if effective == "" && loopDefault != "" {
		effective = loopDefault
	}
	return effective, sessionBind, channelBind, globalBind, loopDefault, nil
}

func peelChannelFlag(args []string) (channel bool, rest []string) {
	for _, arg := range args {
		switch arg {
		case "-c", "--channel":
			channel = true
		default:
			rest = append(rest, arg)
		}
	}
	return channel, rest
}

func configuredModel(agents []agentkit.Agent, agentID agentkit.AgentID) string {
	for _, ag := range agents {
		if ag == nil || ag.ID() != agentID {
			continue
		}
		if m, ok := ag.(interface{ ConfiguredModel() string }); ok {
			return strings.TrimSpace(m.ConfiguredModel())
		}
		return ""
	}
	return ""
}
