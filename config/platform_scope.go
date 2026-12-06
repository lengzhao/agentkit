package config

import (
	"fmt"
	"strings"

	pkconfig "github.com/lengzhao/pluginkit/config"
)

// Validate only the resolved deployment. This is a cross-node configuration
// constraint, not a second instance builder: PluginKit still parses uses and
// validates dependency types and cycles.
func validatePlatformScopes(graph map[string]any) error {
	var visit func(any, string) error
	visit = func(value any, path string) error {
		switch v := value.(type) {
		case map[string]any:
			if v["use"] == "runner" {
				use, err := scopePluginUse(v, path)
				if err != nil {
					return err
				}
				scope, err := configScope(use.Config, "sessionScope", path)
				if err != nil {
					return err
				}
				if err = validatePlatformScope(graph, use.Deps["platform"], path+".deps.platform", scope, map[string]bool{}); err != nil {
					return err
				}
			}
			// Inline runners are supported without constructing any plugin.
			for _, key := range sortedInstanceIDs(v) {
				if key == "config" {
					continue
				}
				if err := visit(v[key], path+"."+key); err != nil {
					return err
				}
			}
		case []any:
			for i, item := range v {
				if err := visit(item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, id := range sortedInstanceIDs(graph) {
		if err := visit(graph[id], id); err != nil {
			return err
		}
	}
	return nil
}

func scopePluginUse(value any, path string) (pkconfig.PluginUse, error) {
	fields, err := pkconfig.Parse(map[string]any{path: value})
	if err != nil {
		return pkconfig.PluginUse{}, err
	}
	return fields[0].Uses[0], nil
}

func configScope(cfg map[string]any, key, path string) (string, error) {
	value := cfg[key]
	if value == nil {
		return "channel", nil
	}
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("%s.config.%s scope must be a string", path, key)
	}
	switch scope := strings.ToLower(strings.TrimSpace(text)); scope {
	case "":
		return "channel", nil
	case "channel", "thread", "user":
		return scope, nil
	default:
		return "", fmt.Errorf("%s.config.%s scope must be channel, thread, or user", path, key)
	}
}

func validatePlatformScope(graph map[string]any, value any, path, runnerScope string, seen map[string]bool) error {
	if value == nil {
		return nil
	}
	if values, ok := value.([]any); ok {
		for i, item := range values {
			if err := validatePlatformScope(graph, item, fmt.Sprintf("%s[%d]", path, i), runnerScope, seen); err != nil {
				return err
			}
		}
		return nil
	}
	if ref, ok := value.(string); ok {
		if seen[ref] {
			return nil
		} // Dependency cycle diagnostics belong to PluginKit.
		seen[ref] = true
		defer delete(seen, ref)
		value = graph[ref]
		path = ref
		if value == nil {
			return nil
		} // Missing dependencies are validated by PluginKit.
	}
	use, err := scopePluginUse(value, path)
	if err != nil {
		return err
	}
	switch use.Use {
	case "platform/multiplex":
		return validatePlatformScope(graph, use.Deps["platforms"], path+".deps.platforms", runnerScope, seen)
	case "platform/lark", "platform/feishu", "platform/slack":
		scope, err := configScope(use.Config, "sessionScope", path)
		if err != nil {
			return err
		}
		if raw, exists := use.Config["runnerSessionScope"]; exists && raw != nil {
			if text, ok := raw.(string); !ok || strings.TrimSpace(text) != "" {
				scope, err = configScope(use.Config, "runnerSessionScope", path)
				if err != nil {
					return err
				}
			}
		}
		if scope != runnerScope {
			return fmt.Errorf("%s: platform slash scope %q does not match runner sessionScope %q; set runnerSessionScope to %q", path, scope, runnerScope, runnerScope)
		}
	}
	return nil
}
