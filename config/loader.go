package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lengzhao/pluginkit/manager"
	"gopkg.in/yaml.v3"
)

const (
	DefaultBasePath    = "config.base.yaml"
	DefaultOverlayPath = "config.yaml"
	DefaultRootID      = "runner.default"
)

// LoadDocument loads L0 base config and optional L1 overlays, prunes unreachable
// instances, then parses. Overlays apply in order, so a later one wins.
func LoadDocument(basePath string, overlayPaths ...string) (manager.Document, error) {
	resolved, err := ResolveFiles(basePath, overlayPaths...)
	if err != nil {
		return manager.Document{}, err
	}
	return manager.FromYAML(resolved)
}

// ResolveFiles merges L0 with each L1 overlay in order and prunes instances
// unreachable from root. Chaining lets a capability stack live in one preset and
// a transport swap in another, instead of every preset restating the whole graph.
func ResolveFiles(basePath string, overlayPaths ...string) ([]byte, error) {
	return resolveFilesReported(basePath, overlayPaths, nil, nil)
}

// ResolveFilesWithReport is ResolveFiles with structured diagnostics and per-call
// options. Missing overlay files retain the optional behavior of ResolveFiles.
func ResolveFilesWithReport(basePath string, overlayPaths []string, opts ...ResolveOption) ([]byte, ResolveReport, error) {
	report := ResolveReport{}
	out, err := resolveFilesReported(basePath, overlayPaths, opts, &report)
	return out, report, err
}

func resolveFilesReported(basePath string, overlayPaths []string, opts []ResolveOption, report *ResolveReport) ([]byte, error) {
	baseRaw, err := os.ReadFile(basePath)
	if err != nil {
		return nil, fmt.Errorf("read base config %q: %w", basePath, err)
	}

	overlays := make([][]byte, 0, len(overlayPaths))
	for _, path := range overlayPaths {
		if path == "" {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			// A missing overlay is not fatal: the default config.yaml is optional.
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("read overlay config %q: %w", path, err)
		}
		overlays = append(overlays, raw)
	}
	interpDir := filepath.Dir(basePath)
	for i := len(overlayPaths) - 1; i >= 0; i-- {
		path := overlayPaths[i]
		if path == "" {
			continue
		}
		if _, err := os.Stat(path); err == nil {
			interpDir = filepath.Dir(path)
			break
		}
	}
	return resolveYAMLReported(interpDir, baseRaw, overlays, opts, report)
}

// ResolveYAML merges base with each overlay in order, expands extends, interpolates
// string values, then prunes unreachable instances. ${env:NAME} expands to
// env:NAME when present; ${var:NAME} expands to the value. Both gate on the
// process environment plus RegisterGraphEnvSource / ResolveOption sources.
func ResolveYAML(interpDir string, base []byte, overlays ...[]byte) ([]byte, error) {
	return resolveYAML(interpDir, base, overlays, nil)
}

// ResolveYAMLWithOptions is ResolveYAML with per-call env gate sources.
func ResolveYAMLWithOptions(interpDir string, base []byte, overlays [][]byte, opts ...ResolveOption) ([]byte, error) {
	return resolveYAML(interpDir, base, overlays, opts)
}

func resolveYAML(interpDir string, base []byte, overlays [][]byte, opts []ResolveOption) ([]byte, error) {
	return resolveYAMLReported(interpDir, base, overlays, opts, nil)
}

func resolveYAMLReported(interpDir string, base []byte, overlays [][]byte, opts []ResolveOption, report *ResolveReport) ([]byte, error) {
	raw, err := parseInstanceMap(base)
	if err != nil {
		return nil, err
	}
	explicitDisabled := map[string]disableReason{}
	for _, overlay := range overlays {
		if len(overlay) == 0 {
			continue
		}
		overlayMap, err := parseInstanceMap(overlay)
		if err != nil {
			return nil, err
		}
		for id, node := range overlayMap {
			if node == nil {
				if existing, ok := raw[id]; !ok {
					return nil, fmt.Errorf("overlay disables unknown instance %q", id)
				} else {
					explicitDisabled[id] = disableReason{
						use:    instanceUseFromAny(existing),
						reason: "explicit_null",
					}
				}
				continue
			}
			delete(explicitDisabled, id)
		}
		raw = mergeInstanceMaps(raw, overlayMap)
	}
	for id, node := range raw {
		if node != nil {
			continue
		}
		if _, ok := explicitDisabled[id]; ok {
			delete(raw, id)
			continue
		}
		return nil, fmt.Errorf("instance %q: null can only be used in overlays to disable an existing instance", id)
	}
	raw, err = expandExtends(raw)
	if err != nil {
		return nil, err
	}
	report.prepare(raw, explicitDisabled)
	required, err := applyDeploymentIntent(raw, explicitDisabled, opts)
	if err != nil {
		return nil, err
	}
	envCtx, err := buildEnvContext(raw, opts)
	if err != nil {
		return nil, err
	}
	raw, disabled, err := pruneUnavailableInstancesReported(raw, interpDir, explicitDisabled, envCtx, report)
	if err != nil {
		return nil, err
	}
	interpolatedFields := report.interpolatedDependencyFields(raw)
	if err := interpolateInstances(raw, interpDir, envCtx); err != nil {
		return nil, err
	}
	report.refreshDependencies(raw, interpolatedFields)
	// Interpolation can reveal references to instances disabled in the first pass.
	// Reuse the same disabled set so these references participate in cascading prune.
	if len(disabled) > 0 {
		raw, err = propagateDisabledPrune(raw, disabled)
		report.recordDisabled(disabled)
		if err != nil {
			return nil, err
		}
	}
	rootID, err := resolveRootID(raw)
	if err != nil {
		return nil, err
	}
	resolved := pruneToReachable(raw, rootID)
	report.finish(resolved, rootID)
	for _, id := range required {
		if _, ok := resolved[id]; !ok {
			return nil, fmt.Errorf("required instance %q did not survive resolution", id)
		}
	}
	if err := validatePlatformScopes(resolved); err != nil {
		return nil, err
	}
	return yaml.Marshal(resolved)
}

// MergeYAML merges two instance graphs. When overlay changes use, the whole node
// is replaced; otherwise config and deps are deep-merged into the base node.
func MergeYAML(base, overlay []byte) ([]byte, error) {
	baseMap, err := parseInstanceMap(base)
	if err != nil {
		return nil, fmt.Errorf("parse base: %w", err)
	}
	if len(overlay) == 0 {
		return base, nil
	}
	overlayMap, err := parseInstanceMap(overlay)
	if err != nil {
		return nil, fmt.Errorf("parse overlay: %w", err)
	}
	merged := mergeInstanceMaps(baseMap, overlayMap)
	return yaml.Marshal(merged)
}

// MergeFromFiles is an alias for ResolveFiles.
func MergeFromFiles(basePath string, overlayPaths ...string) ([]byte, error) {
	return ResolveFiles(basePath, overlayPaths...)
}

// SplitOverlayPaths parses a comma-separated overlay list, e.g.
// "presets/autonomous.yaml,presets/daemon.yaml".
func SplitOverlayPaths(spec string) []string {
	var out []string
	for _, part := range strings.Split(spec, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func parseInstanceMap(raw []byte) (map[string]any, error) {
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	var m map[string]any
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if len(m) == 0 {
		return nil, fmt.Errorf("empty yaml")
	}
	return m, nil
}

func resolveRootID(raw map[string]any) (string, error) {
	if _, ok := raw[DefaultRootID]; ok {
		return DefaultRootID, nil
	}

	referenced := map[string]bool{}
	for _, node := range raw {
		collectReferencedFromNode(node, referenced)
	}
	unreferenced := make([]string, 0)
	for id := range raw {
		if !referenced[id] {
			unreferenced = append(unreferenced, id)
		}
	}
	sort.Strings(unreferenced)
	switch len(unreferenced) {
	case 1:
		return unreferenced[0], nil
	default:
		return "", fmt.Errorf("cannot determine root: multiple unreferenced instances %v", unreferenced)
	}
}

func collectReferencedFromNode(node any, referenced map[string]bool) {
	m, ok := node.(map[string]any)
	if !ok {
		return
	}
	deps, ok := m["deps"].(map[string]any)
	if !ok {
		return
	}
	for _, ref := range deps {
		collectDepRefs(ref, referenced)
	}
}

func collectDepRefs(v any, referenced map[string]bool) {
	walkDepRefs(v, func(id string) {
		referenced[id] = true
	})
}

func pruneToReachable(raw map[string]any, rootID string) map[string]any {
	reachable := map[string]bool{}
	var walk func(string)
	walk = func(id string) {
		if reachable[id] {
			return
		}
		node, ok := raw[id]
		if !ok {
			return
		}
		reachable[id] = true
		m, ok := node.(map[string]any)
		if !ok {
			return
		}
		deps, ok := m["deps"].(map[string]any)
		if !ok {
			return
		}
		for _, ref := range deps {
			walkDepRefs(ref, walk)
		}
	}
	walk(rootID)

	out := make(map[string]any, len(reachable))
	for id := range reachable {
		out[id] = raw[id]
	}
	return out
}

func walkDepRefs(v any, visit func(string)) {
	switch x := v.(type) {
	case string:
		if x != "" {
			visit(x)
		}
	case map[string]any:
		if _, ok := x["use"]; ok {
			if deps, ok := x["deps"].(map[string]any); ok {
				for _, ref := range deps {
					walkDepRefs(ref, visit)
				}
			}
			return
		}
	case []any:
		for _, item := range x {
			walkDepRefs(item, visit)
		}
	case []string:
		for _, id := range x {
			if id != "" {
				visit(id)
			}
		}
	}
}
