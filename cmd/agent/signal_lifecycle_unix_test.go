//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/pluginkit/build"
)

type signalLifecycleRunner struct {
	ctx  context.Context
	mode string
}

func (r *signalLifecycleRunner) Run(ctx context.Context, _ *build.Result) error {
	r.ctx = ctx
	if r.mode == "late" {
		return errors.New("lifecycle run failed before signal")
	}
	fmt.Fprintln(os.Stdout, "ready")
	<-ctx.Done()
	return ctx.Err()
}
func (r *signalLifecycleRunner) Stop(ctx context.Context) error {
	if r.mode == "late" {
		fmt.Fprintln(os.Stdout, "ready")
		select {
		case <-r.ctx.Done():
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if ctx.Err() != nil {
		return errors.New("stop inherited canceled run context")
	}
	f, err := os.OpenFile(os.Getenv("AGENTKIT_SIGNAL_STOP_MARKER"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString("stop\n")
	return err
}
func TestMainSignalAndLateCancellationKeepLegacyResult(t *testing.T) {
	if mode := os.Getenv("AGENTKIT_SIGNAL_HELPER"); mode != "" {
		pluginkit.Register("runner/signal-lifecycle-test", func() (agentkit.Runner, error) { return &signalLifecycleRunner{mode: mode}, nil })
		os.Args = []string{"agent", "-base", os.Getenv("AGENTKIT_SIGNAL_BASE"), "-config", ""}
		main()
		return
	}
	for _, mode := range []string{"run", "late"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			base := filepath.Join(dir, "base.yaml")
			marker := filepath.Join(dir, "stopped")
			if err := os.WriteFile(base, []byte("runner.default: {use: runner/signal-lifecycle-test}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestMainSignalAndLateCancellationKeepLegacyResult$")
			cmd.Env = append(os.Environ(), "AGENTKIT_SIGNAL_HELPER="+mode, "AGENTKIT_SIGNAL_BASE="+base, "AGENTKIT_SIGNAL_STOP_MARKER="+marker)
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer cmd.Process.Kill()
			ready := make(chan string, 1)
			go func() { line, _ := bufio.NewReader(stdout).ReadString('\n'); ready <- line }()
			select {
			case line := <-ready:
				if line != "ready\n" {
					t.Fatalf("not ready: %q", line)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("readiness timeout")
			}
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case err := <-done:
				if mode == "run" {
					if err != nil {
						t.Fatalf("signal failed: %v %s", err, &stderr)
					}
				} else {
					var exit *exec.ExitError
					if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(stderr.String(), "error: run agent: lifecycle run failed before signal") {
						t.Fatalf("late signal swallowed failure: %v %s", err, &stderr)
					}
				}
			case <-time.After(10 * time.Second):
				t.Fatal("exit timeout")
			}
			data, err := os.ReadFile(marker)
			if err != nil || string(data) != "stop\n" {
				t.Fatalf("Stop count/ownership: %q %v", data, err)
			}
		})
	}
}
