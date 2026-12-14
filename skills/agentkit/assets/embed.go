// Package example hosts an AgentKit runner inside a Go application.
package example

import (
	"context"
	"errors"
	"time"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/config"
	_ "github.com/lengzhao/agentkit/plugins"
	"github.com/lengzhao/pluginkit/build"
)

// Run blocks until the configured platform exits or the host cancels ctx.
func Run(ctx context.Context, base string, overlays ...string) error {
	doc, err := config.LoadDocument(base, overlays...)
	if err != nil {
		return err
	}
	runner, result, err := build.Build[agentkit.Runner](ctx, doc.ToGraph(), doc.RootID)
	if err != nil {
		return err
	}
	runErr := runner.Run(ctx, result)
	stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return errors.Join(runErr, runner.Stop(stopCtx))
}
