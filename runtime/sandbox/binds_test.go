package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	capsandbox "github.com/lengzhao/agentkit/cap/sandbox"
)

// Per-call binds (capsandbox.WithBinds) join only that call's view.
func TestPerCallBinds(t *testing.T) {
	s, local, _ := newTestSandbox(t)
	acct, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ref, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := capsandbox.WithBinds(context.Background(),
		capsandbox.Bind{Path: acct, Writable: true}, capsandbox.Bind{Path: ref})

	argv, err := s.WrapArgv(ctx, local, []string{"true"})
	if err != nil {
		t.Fatal(err)
	}
	if mountIndex(argv, "--bind", acct) < 0 || mountIndex(argv, "--ro-bind", ref) < 0 {
		t.Fatalf("binds missing: %v", argv)
	}
	if err := s.CheckWrite(ctx, filepath.Join(acct, "auth.json")); err != nil {
		t.Fatalf("rw bind not writable: %v", err)
	}
	if err := s.CheckRead(ctx, filepath.Join(ref, "x")); err != nil {
		t.Fatalf("ro bind not readable: %v", err)
	}
	if err := s.CheckWrite(ctx, filepath.Join(ref, "x")); !errors.Is(err, capsandbox.ErrDenied) {
		t.Fatalf("ro bind writable: %v", err)
	}

	// Without the ctx binds (same tenant, cached view) the paths stay outside.
	plain, err := s.WrapArgv(context.Background(), local, []string{"true"})
	if err != nil {
		t.Fatal(err)
	}
	if mountIndex(plain, "--bind", acct) >= 0 {
		t.Fatalf("bind leaked into the cached view: %v", plain)
	}
	if err := s.CheckRead(context.Background(), filepath.Join(acct, "auth.json")); !errors.Is(err, capsandbox.ErrDenied) {
		t.Fatalf("bind visible without ctx: %v", err)
	}
}

func TestPerCallBindsFailClosed(t *testing.T) {
	s, local, global := newTestSandbox(t)
	hidden := filepath.Join(global, "private")
	if err := os.MkdirAll(hidden, 0o700); err != nil {
		t.Fatal(err)
	}
	s.hidePaths = []string{"global:private"}
	for name, b := range map[string]capsandbox.Bind{
		"relative": {Path: "accounts/a"},
		"missing":  {Path: filepath.Join(t.TempDir(), "nope")},
		"masked":   {Path: hidden, Writable: true},
	} {
		ctx := capsandbox.WithBinds(context.Background(), b)
		if _, err := s.WrapArgv(ctx, local, []string{"true"}); err == nil {
			t.Fatalf("%s bind accepted", name)
		}
	}
}

func TestCallTarget(t *testing.T) {
	s, local, _ := newTestSandbox(t)
	for _, rw := range []bool{false, true} {
		src, _ := filepath.EvalSymlinks(t.TempDir())
		t.Run(filepath.Base(src), func(t *testing.T) {
			t.Parallel()
			const dst = "/run/agent/config"
			b := capsandbox.Bind{Path: src, Target: dst, Writable: rw}
			ctx := capsandbox.WithBinds(context.Background(), b)
			if _, err := s.WrapArgv(ctx, local, []string{"true"}); err != nil {
				t.Fatal(err)
			}
			if p, ok := s.TranslatePath(ctx, dst+"/auth"); !ok || p != filepath.Join(src, "auth") {
				t.Fatal(p)
			}
			if (s.CheckWrite(ctx, dst+"/auth") == nil) != rw || s.CheckRead(ctx, src) == nil {
				t.Fatal("unexpected access")
			}
			if _, ok := s.TranslatePath(context.Background(), dst); ok {
				t.Fatal("leaked map")
			}
			if _, err := s.WrapArgv(capsandbox.WithBinds(ctx, b), local, []string{"true"}); err == nil {
				t.Fatal("duplicate")
			}
		})
	}
}
