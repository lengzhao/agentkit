package launcher

import (
	"errors"
	"fmt"
	"github.com/lengzhao/agentkit/config"
	"github.com/lengzhao/agentkit/runtime/application"
	"strings"
)

var errIncompatibleOverrides = errors.New("explicit AgentKit runtime flags require agentkit/app/main")

func configureMain(graph map[string]any, seen map[string]bool, base, overlay, level string) (string, error) {
	node, ok := graph["main"].(map[string]any)
	if !ok {
		return "", errors.New("application graph requires a main object")
	}
	kind, ok := node["use"].(string)
	if !ok || kind == "" {
		return "", errors.New("application main requires a non-empty use string")
	}
	if kind != application.Kind {
		for _, name := range []string{"base", "config", "log-level"} {
			if seen[name] {
				return "", errIncompatibleOverrides
			}
		}
		return kind, nil
	}
	var cfg map[string]any
	if raw, exists := node["config"]; exists && raw != nil {
		cfg, ok = raw.(map[string]any)
		if !ok {
			return "", errors.New("application main config must be an object")
		}
	}
	if cfg == nil {
		cfg = map[string]any{}
		node["config"] = cfg
	}
	// JSON matches struct fields case-insensitively. A second spelling can
	// override the canonical CLI value during decoding, so reject aliases first.
	for key := range cfg {
		for _, canonical := range []string{"basePath", "overlayPaths", "overlayDisplay", "logLevel"} {
			if key != canonical && strings.EqualFold(key, canonical) {
				return "", fmt.Errorf("noncanonical application main field %q; use %q", key, canonical)
			}
		}
	}
	if _, ok := cfg["basePath"]; !ok || seen["base"] {
		cfg["basePath"] = base
	}
	if _, ok := cfg["overlayPaths"]; !ok || seen["config"] {
		cfg["overlayPaths"] = config.SplitOverlayPaths(overlay)
		cfg["overlayDisplay"] = overlay
	}
	if _, ok := cfg["logLevel"]; !ok || seen["log-level"] {
		cfg["logLevel"] = level
	}
	// The launcher maps only application metadata, not the resolved business graph.
	return kind, nil
}
