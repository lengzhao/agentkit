package launcher

import (
	"context"
	"errors"
	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/config"
	"github.com/lengzhao/agentkit/runtime/application/terminal"
	"github.com/lengzhao/pluginkit/build"
	"github.com/lengzhao/pluginkit/manager"
	"log/slog"
	"os"
)

func runManager(addr, basePath, overlayPath string) error {
	opts := manager.Options{
		Addr:          addr,
		ValidateBuild: validateRunnerBuild,
	}
	if merged, err := config.MergeFromFiles(basePath, config.SplitOverlayPaths(overlayPath)...); err == nil {
		opts.InitialYAML = string(merged)
		slog.Info("manager preloaded config", "base", basePath, "overlay", overlayPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return terminal.Failure("load config", err)
	}
	if err := manager.Run(opts); err != nil {
		return terminal.Failure("manager", err)
	}
	return nil
}

func validateRunnerBuild(ctx context.Context, doc manager.Document) error {
	if doc.Plugin.Use != "runner" {
		return nil
	}
	_, _, err := build.Build[agentkit.Runner](ctx, doc.ToGraph(), doc.RootID)
	return err
}
