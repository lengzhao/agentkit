// Package launcher retains AgentKit's command language inside a bootstrap plugin.
package launcher

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/lengzhao/agentkit/config"
	"github.com/lengzhao/agentkit/runtime/application"
	"github.com/lengzhao/agentkit/runtime/application/terminal"
	configcommand "github.com/lengzhao/agentkit/runtime/command/config"
	"github.com/lengzhao/pluginkit/app/configio"
	"github.com/lengzhao/pluginkit/app/launch"
)

const Kind = "agentkit/app/launcher"

type Config struct {
	ProgramName string `json:"programName"`
	// ProcessLogging enables the executable-only logging policy on os.Stderr.
	ProcessLogging bool `json:"processLogging,omitempty"`
}
type Deps struct {
	Source launch.Source `json:"source"`
}
type launcher struct {
	cfg    Config
	source launch.Source
}

func New(cfg Config, deps Deps) (launch.Launcher, error) {
	if deps.Source == nil {
		return nil, errors.New("agentkit launcher requires source")
	}
	if cfg.ProgramName == "" {
		cfg.ProgramName = "agent"
	}
	return &launcher{cfg: cfg, source: deps.Source}, nil
}
func (l *launcher) Execute(ctx context.Context, call launch.Invocation) error {
	if call.Out == nil {
		call.Out = io.Discard
	}
	if call.Err == nil {
		call.Err = io.Discard
	}
	if len(call.Args) > 0 && call.Args[0] == "config" {
		call.Args = call.Args[1:]
		return configcommand.Execute(ctx, call)
	}
	fs := flag.NewFlagSet(l.cfg.ProgramName, flag.ContinueOnError)
	fs.SetOutput(call.Err)
	managerMode := fs.Bool("manager", false, "start plugin manager web UI")
	addr := fs.String("addr", ":8080", "manager HTTP listen address")
	base := fs.String("base", config.DefaultBasePath, "L0 base config YAML path")
	overlay := fs.String("config", config.DefaultOverlayPath, "L1 override YAML path(s), comma-separated; later files win")
	logLevel := fs.String("log-level", envOr("AGENTKIT_LOG_LEVEL", "debug"), "log level: debug, info, warn, error")
	appConfig := fs.String("app-config", "", "application main graph YAML path")
	if err := fs.Parse(call.Args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return terminal.Silent(2)
	}
	seen := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	if seen["app-config"] && *appConfig == "" {
		fmt.Fprintln(call.Err, "--app-config requires a non-empty path")
		return terminal.Silent(2)
	}
	if l.cfg.ProcessLogging {
		application.ConfigureProcessLogging(*logLevel)
	}
	if *managerMode {
		if seen["app-config"] {
			fmt.Fprintln(call.Err, "--app-config cannot be combined with -manager")
			return terminal.Silent(2)
		}
		return runManager(*addr, *base, *overlay)
	}
	graph := map[string]any{"main": map[string]any{"use": application.Kind}}
	if seen["app-config"] {
		doc, err := l.source.Load(ctx, *appConfig)
		if err != nil {
			return terminal.Failure("load app config", err)
		}
		graph, err = configio.Decode(doc)
		if err != nil {
			return terminal.Failure("load app config", err)
		}
	}
	kind, err := configureMain(graph, seen, *base, *overlay, *logLevel)
	if err != nil {
		if errors.Is(err, errIncompatibleOverrides) {
			fmt.Fprintln(call.Err, err)
			return terminal.Silent(2)
		}
		return terminal.Failure("load app config", err)
	}
	if kind == application.Kind {
		cfg := graph["main"].(map[string]any)["config"].(map[string]any)
		if level, ok := cfg["logLevel"].(string); ok && l.cfg.ProcessLogging {
			application.ConfigureProcessLogging(level)
		}
	}
	return terminal.UnwrapOperation(launch.RunMain(ctx, graph, "main", call), "main", kind)
}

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
