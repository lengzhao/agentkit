package application

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/runtime/application/terminal"
	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/pluginkit/app/launch"
	"github.com/lengzhao/pluginkit/build"
)

var applicationTestIDs atomic.Int64

type appRunnerProbe struct {
	run  func(context.Context, *build.Result) error
	stop func(context.Context) error
}

func (p *appRunnerProbe) Run(ctx context.Context, r *build.Result) error { return p.run(ctx, r) }
func (p *appRunnerProbe) Stop(ctx context.Context) error                 { return p.stop(ctx) }
func applicationTestBase(t *testing.T, r agentkit.Runner) string {
	t.Helper()
	kind := fmt.Sprintf("runner/application-test-%d", applicationTestIDs.Add(1))
	pluginkit.Register(kind, func() (agentkit.Runner, error) { return r, nil })
	path := filepath.Join(t.TempDir(), "base.yaml")
	if err := os.WriteFile(path, []byte("runner.default:\n  use: "+kind+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
func TestApplicationMainGraphPassesResultAndStopsOnce(t *testing.T) {
	runs, stops := 0, 0
	probe := &appRunnerProbe{run: func(_ context.Context, result *build.Result) error {
		runs++
		if result == nil || len(result.Instances) != 1 || result.Instances[0].Value == nil {
			t.Fatal("lost constructed result")
		}
		return nil
	}, stop: func(ctx context.Context) error {
		stops++
		deadline, ok := ctx.Deadline()
		if ctx.Err() != nil || !ok || time.Until(deadline) > 3*time.Second {
			t.Fatal("lost independent Stop budget")
		}
		return errors.New("warning only")
	}}
	base := applicationTestBase(t, probe)
	kind := fmt.Sprintf("test/application-main-%d", applicationTestIDs.Add(1))
	pluginkit.Register(kind, New)
	if err := launch.RunMain(context.Background(), map[string]any{"main": map[string]any{"use": kind, "config": map[string]any{"basePath": base, "overlayPaths": []any{}}}}, "main", launch.Invocation{}); err != nil || runs != 1 || stops != 1 {
		t.Fatal(err, runs, stops)
	}
}
func TestApplicationMainFreezesRunFailureBeforeStopCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	boom := errors.New("runner failed before cancel")
	stops := 0
	probe := &appRunnerProbe{run: func(context.Context, *build.Result) error { return boom }, stop: func(ctx context.Context) error {
		stops++
		if ctx.Err() != nil {
			t.Fatal("stop context canceled")
		}
		cancel()
		return nil
	}}
	root, err := New(Config{BasePath: applicationTestBase(t, probe)})
	if err != nil {
		t.Fatal(err)
	}
	root.(launch.InvocationReceiver).SetInvocation(launch.Invocation{})
	err = root.Run(ctx)
	var result *terminal.Error
	if !errors.As(err, &result) || result.Code != 1 || !errors.Is(err, boom) || stops != 1 {
		t.Fatalf("late cancel rewrote failure: %v stops=%d", err, stops)
	}
}
func TestApplicationMainRequiresInvocationBeforeFileAccess(t *testing.T) {
	root, err := New(Config{BasePath: "missing-application-base"})
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Run(context.Background()); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatal("unbound root read configuration", err)
	}
}

func TestApplicationMainUsesBorrowedDiagnosticStream(t *testing.T) {
	old := slog.Default()
	defer slog.SetDefault(old)
	var stderr bytes.Buffer
	probe := &appRunnerProbe{run: func(context.Context, *build.Result) error { return nil }, stop: func(context.Context) error { return nil }}
	root, err := New(Config{BasePath: applicationTestBase(t, probe)})
	if err != nil {
		t.Fatal(err)
	}
	root.(launch.InvocationReceiver).SetInvocation(launch.Invocation{Err: &stderr})
	if err := root.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "config loaded") || !strings.Contains(stderr.String(), "agent stopped") {
		t.Fatalf("main ignored borrowed diagnostic stream: %q", stderr.String())
	}
}

func TestInvocationLoggingDoesNotReplaceHostLogger(t *testing.T) {
	var host, first, second bytes.Buffer
	old := slog.Default()
	defer slog.SetDefault(old)
	slog.SetDefault(slog.New(slog.NewTextHandler(&host, nil)))
	run := func(w *bytes.Buffer, marker string) {
		probe := &appRunnerProbe{run: func(context.Context, *build.Result) error { slog.Info(marker); return nil }, stop: func(context.Context) error { return nil }}
		root, _ := New(Config{BasePath: applicationTestBase(t, probe)})
		root.(launch.InvocationReceiver).SetInvocation(launch.Invocation{Err: w})
		if err := root.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	run(&first, "host-first")
	run(&second, "host-second")
	slog.Info("host-after")
	for _, marker := range []string{"host-first", "host-second", "host-after"} {
		if !strings.Contains(host.String(), marker) || strings.Contains(first.String(), marker) || strings.Contains(second.String(), marker) {
			t.Fatalf("host log escaped invocation: %s", marker)
		}
	}
	if !strings.Contains(first.String(), "agent stopped") || !strings.Contains(second.String(), "agent stopped") {
		t.Fatal("missing local lifecycle logs")
	}
}

type borrowedOutput struct {
	bytes.Buffer
	closes int
}

func (w *borrowedOutput) Close() error { w.closes++; return nil }
func TestMainDropsBindingAfterFailureWithoutClosingBorrowedOutput(t *testing.T) {
	root, _ := New(Config{BasePath: filepath.Join(t.TempDir(), "missing.yaml")})
	var out, stderr borrowedOutput
	root.(launch.InvocationReceiver).SetInvocation(launch.Invocation{Out: &out, Err: &stderr})
	if err := root.Run(context.Background()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := root.Run(context.Background()); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatal("binding survived failed Run", err)
	}
	if out.closes != 0 || stderr.closes != 0 {
		t.Fatal("closed borrowed output")
	}
}
