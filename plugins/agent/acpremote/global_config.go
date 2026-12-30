package acpremote

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	capacp "github.com/lengzhao/agentkit/cap/acp"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/cap/filesystem"
)

// Writers to the same defaults file are serialized across runtime instances.
// Readers use atomic filesystem snapshots and never wait for remote validation.
var globalConfigLocks sync.Map // resolved defaults path -> *requestMutex

type globalConfigStore struct {
	fs      filesystem.Service
	agentID agentkit.AgentID
}

type globalConfigOptions map[string]acp.SessionConfigOption

func (s *globalConfigStore) path() string {
	return "global:acp/defaults." + base64.RawURLEncoding.EncodeToString([]byte(s.agentID)) + ".json"
}

func (s *globalConfigStore) load(ctx context.Context) (globalConfigOptions, error) {
	options := make(globalConfigOptions)
	if s == nil {
		return options, nil
	}
	raw, err := s.fs.Read(ctx, s.path())
	if errors.Is(err, os.ErrNotExist) {
		return options, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read global ACP defaults: %w", err)
	}
	if err := json.Unmarshal(raw, &options); err != nil {
		return nil, fmt.Errorf("decode global ACP defaults: %w", err)
	}
	if options == nil {
		options = make(globalConfigOptions)
	}
	return options, nil
}

func (s *globalConfigStore) save(ctx context.Context, options globalConfigOptions) error {
	raw, err := json.Marshal(options)
	if err != nil {
		return err
	}
	return s.fs.Write(ctx, s.path(), raw, filesystem.WithPerm(0600))
}

func configPriority(option acp.SessionConfigOption) int {
	if s := option.Select; s != nil && s.Category != nil {
		switch string(*s.Category) {
		case "mode":
			return 0
		case "model":
			return 1
		}
	}
	id, _ := configOptionValue(option)
	switch id {
	case "mode":
		return 0
	case "model":
		return 1
	}
	return 2
}

func sortedGlobalConfig(options globalConfigOptions) []acp.SessionConfigOption {
	sorted := make([]acp.SessionConfigOption, 0, len(options))
	for _, option := range options {
		sorted = append(sorted, option)
	}
	sort.Slice(sorted, func(i, j int) bool {
		a, b := configPriority(sorted[i]), configPriority(sorted[j])
		if a != b {
			return a < b
		}
		ai, _ := configOptionValue(sorted[i])
		bi, _ := configOptionValue(sorted[j])
		return ai < bi
	})
	return sorted
}

// Resolve semantic options again after every RPC: changing model or mode may
// replace IDs, available choices or dependent current values.
func resolveSavedConfig(options []acp.SessionConfigOption, saved acp.SessionConfigOption) (acp.SessionConfigOption, bool) {
	if s := saved.Select; s != nil && s.Category != nil {
		target := ""
		switch string(*s.Category) {
		case "mode":
			target = "mode"
		case "model":
			target = "model"
		case "thought_level":
			target = "effort"
		}
		if target != "" {
			if option := subcommandConfigOption(options, target); option != nil {
				return acp.SessionConfigOption{Select: option}, true
			}
		}
	}
	id, _ := configOptionValue(saved)
	return findConfigOption(options, id)
}

func applyGlobalConfig(ctx context.Context, proc *subprocess, remote acp.SessionId, options []acp.SessionConfigOption, defaults globalConfigOptions) ([]acp.SessionConfigOption, error) {
	for _, saved := range sortedGlobalConfig(defaults) {
		id, value := configOptionValue(saved)
		option, ok := resolveSavedConfig(options, saved)
		if !ok {
			return nil, fmt.Errorf("global ACP default %q is not exposed by this agent", id)
		}
		req, err := configSetRequest(remote, option, value)
		if err != nil {
			return nil, fmt.Errorf("global ACP default %q: %w", id, err)
		}
		resp, err := proc.conn.SetSessionConfigOption(ctx, req)
		if err != nil {
			return nil, wrapACPStageError("session/set_config_option (global default "+id+")", err)
		}
		options = resp.ConfigOptions
		proc.updateConfig(options)
	}
	return options, nil
}

func (a *Runtime) globalConfigBridge() *bridge {
	// Guarded by configBridgeMu, which some callers already hold when calling
	// this (a requestMutex is not reentrant): never lock here.
	if a.configBridge == nil {
		// Configuration discovery never prompts, replays history or applies defaults
		// automatically. It must not alter an existing conversation's remote session.
		// Created outside the pool: this connection belongs to config discovery,
		// not to any session.
		a.configBridge = newBridge(a.cfg, a.workspace, a.fs, nil, nil, a.telemetry, a.sandbox, nil)
	}
	return a.configBridge
}

func (c acpCommand) globalConfig(ctx context.Context, args acpCommandArgs) (string, error) {
	store := &globalConfigStore{fs: c.runtime.fs, agentID: c.runtime.id}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if args.action == "show" {
		defaults, err := store.load(ctx)
		if err != nil {
			return "", err
		}
		return c.showGlobalConfig(defaults, args), nil
	}
	key, err := c.runtime.workspace.Resolve(ctx, store.path())
	if err != nil {
		return "", err
	}
	value, _ := globalConfigLocks.LoadOrStore(key, &requestMutex{})
	lock := value.(*requestMutex)
	if err := lock.Lock(ctx); err != nil {
		return "", err
	}
	defer lock.Unlock()
	defaults, err := store.load(ctx)
	if err != nil {
		return "", err
	}
	if args.action == "reset" {
		if args.target == "" && args.id == "" {
			defaults = make(globalConfigOptions)
		} else {
			id := args.id
			if args.target != "" {
				if option := subcommandConfigOption(sortedGlobalConfig(defaults), args.target); option != nil {
					id = string(option.Id)
				} else {
					id = args.target
				}
			}
			delete(defaults, id)
		}
		if err := store.save(ctx, defaults); err != nil {
			return "", err
		}
		return c.showGlobalConfig(defaults, args), nil
	}
	if err := c.runtime.configBridgeMu.Lock(ctx); err != nil {
		return "", err
	}
	defer c.runtime.configBridgeMu.Unlock()
	b := c.runtime.globalConfigBridge()
	// Never reuse a subprocess across requests: cwd, credentials and the sandbox
	// view belong to the caller's workspace. Reuse only the idle connection loop.
	defer b.releaseSubprocess()
	ctx = context.WithValue(ctx, subprocessContextKey{}, c.runtime.processCtx)
	proc, err := b.ensureConn(ctx)
	if err != nil {
		return "", err
	}
	cwd, err := b.resolveCwd(ctx)
	if err != nil {
		return "", err
	}
	resp, err := proc.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}})
	if err != nil {
		return "", wrapACPStageError("session/new (global config)", err)
	}
	// Apply only upstream defaults before resolving/validating this option.
	// A stale value being replaced must not prevent its own repair.
	priority := 2
	switch args.target {
	case "mode":
		priority = 0
	case "model":
		priority = 1
	}
	if args.target == "" {
		if selected, ok := findConfigOption(resp.ConfigOptions, args.id); ok {
			priority = configPriority(selected)
		}
	}
	upstream := make(globalConfigOptions)
	for key, saved := range defaults {
		if configPriority(saved) < priority {
			upstream[key] = saved
		}
	}
	options, err := applyGlobalConfig(ctx, proc, resp.SessionId, resp.ConfigOptions, upstream)
	if err != nil {
		return "", err
	}
	var option acp.SessionConfigOption
	var ok bool
	if args.target != "" {
		if selected := subcommandConfigOption(options, args.target); selected != nil {
			option = acp.SessionConfigOption{Select: selected}
			ok = true
		}
	} else {
		option, ok = findConfigOption(options, args.id)
	}
	if !ok {
		return "", fmt.Errorf("this ACP agent does not expose configuration %q", args.target+args.id)
	}
	if _, err := configSetRequest(resp.SessionId, option, args.value); err != nil {
		return "", err
	}
	// Copy the selected union member: snapshots from the SDK remain immutable.
	if option.Select != nil {
		copy := *option.Select
		copy.CurrentValue = acp.SessionConfigValueId(args.value)
		option.Select = &copy
	}
	if option.Boolean != nil {
		copy := *option.Boolean
		copy.CurrentValue = args.value == "true"
		option.Boolean = &copy
	}
	id, _ := configOptionValue(option)
	for key, saved := range defaults {
		if resolved, ok := resolveSavedConfig(options, saved); ok {
			if resolvedID, _ := configOptionValue(resolved); resolvedID == id {
				delete(defaults, key)
			}
		}
	}
	defaults[id] = option
	options, err = applyGlobalConfig(ctx, proc, resp.SessionId, options, defaults)
	if err != nil {
		return "", err
	}
	// Save authoritative values and refreshed metadata only for explicit defaults.
	refreshed := make(globalConfigOptions, len(defaults))
	for _, saved := range defaults {
		selected, ok := resolveSavedConfig(options, saved)
		if !ok {
			return "", fmt.Errorf("remote removed a configured global option")
		}
		key, _ := configOptionValue(selected)
		refreshed[key] = selected
	}
	if err := store.save(ctx, refreshed); err != nil {
		return "", err
	}
	return c.showGlobalConfig(refreshed, args), nil
}

func (c acpCommand) showGlobalConfig(defaults globalConfigOptions, args acpCommandArgs) string {
	var out strings.Builder
	fmt.Fprintf(&out, "ACP agent: %s (global defaults; new sessions only)\n", c.runtime.id)
	options := sortedGlobalConfig(defaults)
	filter := args.id
	if args.target != "" {
		if option := subcommandConfigOption(options, args.target); option != nil {
			filter = string(option.Id)
		} else {
			filter = args.target
		}
	}
	found := false
	for _, option := range options {
		id, value := configOptionValue(option)
		if filter != "" && id != filter {
			continue
		}
		fmt.Fprintf(&out, "\n%s\n  global default: %s\n", id, value)
		found = true
	}
	if !found {
		if filter == "" {
			out.WriteString("\nglobal defaults: (not set)\n")
		} else {
			fmt.Fprintf(&out, "\n%s\n  global default: (not set)\n", filter)
		}
	}
	fmt.Fprintf(&out, "\n/%s\n", c.Name())
	return out.String()
}

// applySessionConfig overlays the deployment's choices without modifying
// persisted slash-command defaults. On restore only explicit choices apply.
// InspectPreferences uses a disposable ACP session without MCP servers,
// conversation history, persisted defaults or a model prompt. It returns the
// advertised choices even if the requested value was rejected.
func (a *Runtime) InspectPreferences(ctx context.Context, pref capacp.RuntimeChoice) (capacp.RuntimeObservation, error) {
	var obs capacp.RuntimeObservation
	if pref.Revision < 1 {
		return obs, fmt.Errorf("missing preference revision")
	}
	b := newBridge(a.cfg, a.workspace, a.fs, nil, nil, a.telemetry, a.sandbox, nil)
	defer b.Close()
	proc, err := b.ensureConn(ctx)
	if err != nil {
		return obs, err
	}
	cwd, err := b.resolveCwd(ctx)
	if err != nil {
		return obs, err
	}
	resp, err := proc.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}})
	if err != nil {
		return obs, wrapACPStageError("session/new (inspection)", err)
	}
	proc.updateConfig(resp.ConfigOptions)
	err = b.configure(ctx, proc, resp.SessionId, nil, pref)
	return currentObservation(proc, err), err
}

func currentObservation(proc *subprocess, err error) capacp.RuntimeObservation {
	options, _ := proc.configSnapshot()
	obs := observeOptions(options)
	obs.Confirmed = err == nil
	return obs
}

func (b *bridge) applySessionConfig(ctx context.Context, proc *subprocess, remote acp.SessionId, defaults globalConfigOptions, pref capacp.RuntimeChoice) error {
	err := b.configure(ctx, proc, remote, defaults, pref)
	if pref.Revision > 0 {
		if feedbackErr := b.preferences.ObservePreferences(ctx, pref, currentObservation(proc, err)); feedbackErr != nil {
			slog.Warn("ACP preference feedback unavailable", "revision", pref.Revision)
		}
	}
	return err
}

func (b *bridge) configure(ctx context.Context, proc *subprocess, remote acp.SessionId, defaults globalConfigOptions, pref capacp.RuntimeChoice) error {
	model, effort := b.cfg.Model, b.cfg.Effort
	if pref.Revision > 0 {
		// Do not persist a host choice as a global slash-command default.
		defaults = nil
		if pref.Model != "" {
			model, effort = pref.Model, pref.Effort
		}
	}
	if len(defaults) == 0 && model == "" && effort == "" {
		return nil
	}
	options, _ := proc.configSnapshot()
	if defaults == nil {
		defaults = globalConfigOptions{}
	}
	for _, setting := range []struct{ target, category, value string }{
		{"model", "model", model}, {"effort", "thought_level", effort},
	} {
		if setting.value == "" {
			continue
		}
		for key, saved := range defaults {
			if subcommandConfigOption([]acp.SessionConfigOption{saved}, setting.target) != nil {
				delete(defaults, key)
			}
		}
		cat := acp.SessionConfigOptionCategory(setting.category)
		defaults[setting.target] = acp.SessionConfigOption{Select: &acp.SessionConfigOptionSelect{
			Category: &cat, Id: acp.SessionConfigId(setting.target), CurrentValue: acp.SessionConfigValueId(setting.value),
		}}
	}
	actual, err := applyGlobalConfig(ctx, proc, remote, options, defaults)
	if err != nil {
		return err
	}
	for target, want := range map[string]string{"model": model, "effort": effort} {
		if want != "" {
			choice := subcommandConfigOption(actual, target)
			if choice == nil || string(choice.CurrentValue) != want {
				return fmt.Errorf("ACP adapter did not confirm %s %q", target, want)
			}
		}
	}
	return nil
}

func observeOptions(options []acp.SessionConfigOption) capacp.RuntimeObservation {
	var obs capacp.RuntimeObservation
	for _, entry := range []struct {
		target  string
		value   *string
		choices *[]string
	}{
		{"model", &obs.Model, &obs.Models}, {"effort", &obs.Effort, &obs.Efforts},
	} {
		if sel := subcommandConfigOption(options, entry.target); sel != nil {
			*entry.value = string(sel.CurrentValue)
			// Grouped ACP menus may repeat the current model under favorites.
			seen := make(map[string]bool)
			for _, choice := range configChoices(sel) {
				id := string(choice.Value)
				if strings.TrimSpace(id) == "" || seen[id] {
					continue
				}
				seen[id] = true
				*entry.choices = append(*entry.choices, id)
			}
		}
	}
	return obs
}
