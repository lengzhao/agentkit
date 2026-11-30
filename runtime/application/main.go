// Package application implements the opt-in AgentKit Runnable main plugin.
package application

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/config"
	"github.com/lengzhao/agentkit/runtime/application/terminal"
	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/pluginkit/app/launch"
	"github.com/lengzhao/pluginkit/build"
)

const Kind = "agentkit/app/main"

// Config holds application startup metadata, never the resolved Runner graph.
type Config struct {
	BasePath     string   `json:"basePath"`
	OverlayPaths []string `json:"overlayPaths"`
	// OverlayDisplay preserves the original CLI spelling in config-loaded logs.
	OverlayDisplay string `json:"overlayDisplay,omitempty"`
	LogLevel       string `json:"logLevel,omitempty"`
}
type mainRoot struct {
	cfg   Config
	call  launch.Invocation
	bound bool
}

func New(cfg Config) (pluginkit.Runnable, error) {
	cfg.OverlayPaths = append([]string(nil), cfg.OverlayPaths...)
	return &mainRoot{cfg: cfg}, nil
}
func (m *mainRoot) SetInvocation(call launch.Invocation) {
	call.Args = append([]string(nil), call.Args...)
	if call.Out == nil {
		call.Out = io.Discard
	}
	if call.Err == nil {
		call.Err = io.Discard
	}
	m.call = call
	m.bound = true
}
func (m *mainRoot) Run(parent context.Context) error {
	if !m.bound {
		return errors.New("agentkit main requires launch.RunMain invocation binding")
	}
	defer func() { m.call = launch.Invocation{}; m.bound = false }()
	logger := NewLogger(m.cfg.LogLevel, m.call.Err)
	if parent == nil {
		return errors.New("nil application context")
	}
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()
	doc, err := config.LoadDocument(m.cfg.BasePath, m.cfg.OverlayPaths...)
	if err != nil {
		return terminal.Failure("load config", err)
	}
	overlay := m.cfg.OverlayDisplay
	if overlay == "" {
		overlay = strings.Join(m.cfg.OverlayPaths, ",")
	}
	logConfigLoaded(logger, m.cfg.BasePath, overlay, doc)
	runner, result, err := build.Build[agentkit.Runner](ctx, doc.ToGraph(), doc.RootID)
	if err != nil {
		return terminal.Failure("build runner", err)
	}
	logRunnerBuilt(logger, result)
	logger.Info("runner starting")
	runErr := runner.Run(ctx, result)
	runFailed := runErr != nil && ctx.Err() == nil
	if ctx.Err() != nil {
		logger.Info("agent shutting down", "signal", ctx.Err())
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := runner.Stop(stopCtx); err != nil {
		logger.Warn("runner stop", "err", err)
	}
	logger.Info("agent stopped")
	if runFailed {
		return terminal.Failure("run agent", runErr)
	}
	return nil
}
