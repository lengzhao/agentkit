package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestPreserveIdentityWrap(t *testing.T) {
	s, local, _ := newTestSandbox(t)
	s.preserveIdentity = true
	s.roFloorFlag = true
	argv, err := s.WrapArgv(context.Background(), local, []string{"true"})
	if err != nil {
		t.Fatal(err)
	}
	for flag, want := range map[string]int{"--uid": os.Getuid(), "--gid": os.Getgid()} {
		i := slices.Index(argv, flag)
		if i < 0 || argv[i+1] != strconv.Itoa(want) {
			t.Fatalf("%s must preserve %d: %v", flag, want, argv)
		}
	}
	if !slices.Contains(argv, "--unshare-user") || !slices.Contains(argv, "--unshare-pid") {
		t.Fatal(argv)
	}
}

func TestPreserveIdentityFailsClosed(t *testing.T) {
	// An unusable bwrap must never turn this explicit isolation request into passthrough.
	t.Setenv("PATH", t.TempDir())
	no := false
	for _, mode := range []string{ModeOff, ModeAuto, ModeBwrap} {
		_, err := New(Config{Mode: mode, PreserveIdentity: true, FailIfUnavailable: &no, TmpBase: filepath.Join(t.TempDir(), "tmp")}, newSandboxDeps(t))
		if err == nil {
			t.Fatalf("mode %s accepted unavailable identity sandbox", mode)
		}
	}
}

func TestPreserveIdentityRequiresNativeReadOnlyFloor(t *testing.T) {
	s, local, _ := newTestSandbox(t)
	s.preserveIdentity = true
	if _, err := s.WrapArgv(context.Background(), local, []string{"true"}); err == nil {
		t.Fatal("accepted shell remount fallback")
	}
}

func TestPreserveIdentityProbeAndNativeFloor(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("requires non-root caller")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bwrap")
	// A shell stub records the real probe argv; it does not replace WrapArgv tests.
	log := filepath.Join(dir, "args")
	t.Setenv("PROBE_LOG", log)
	t.Setenv("PATH", dir)
	script := []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$PROBE_LOG\"\ncase \" $* \" in *' --remount-ro '*) exit 1;; esac\n")
	if err := os.WriteFile(bin, script, 0700); err != nil {
		t.Fatal(err)
	}
	_, err := New(Config{Mode: ModeBwrap, PreserveIdentity: true}, newSandboxDeps(t))
	if err == nil || !strings.Contains(err.Error(), "native --remount-ro") {
		t.Fatalf("expected native floor rejection, got %v", err)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		want := "--uid " + strconv.Itoa(os.Getuid()) + " --gid " + strconv.Itoa(os.Getgid())
		if !strings.Contains(line, want) {
			t.Fatalf("probe identity mismatch: %s", line)
		}
	}
}
