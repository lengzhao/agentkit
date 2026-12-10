//go:build unix

package acpremote

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	capsandbox "github.com/lengzhao/agentkit/cap/sandbox"
)

func TestLoginProcessCtxCancelKillsGroup(t *testing.T) {
	t.Parallel()
	m := testLoginManager(t)
	m.promptWait = 300 * time.Millisecond
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	script := filepath.Join(dir, "login.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 300 & echo $! > "+pidFile+"; wait\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	processCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd, err := buildACPCmd(context.Background(), processCtx, capsandbox.Disabled(), dir, []string{"/bin/sh", script}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(context.Background(), "k", cmd); err != nil {
		t.Fatal(err)
	}
	child := waitPidFile(t, pidFile)
	// Shutdown cancels processCtx; the grandchild must not outlive it.
	cancel()
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(child, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(child, syscall.SIGKILL)
			t.Fatal("grandchild survived processCtx cancel")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func waitPidFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if raw, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid file %s not written", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
