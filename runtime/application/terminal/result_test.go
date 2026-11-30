package terminal

import (
	"context"
	"errors"
	"testing"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/pluginkit/build"
)

func TestOwnOperationProjectionPreservesBusinessBoundary(t *testing.T) {
	const kind = "test/terminal-projection"
	// Register only once: this test may execute multiple times in a process.
	if _, ok := pluginkit.Lookup(kind); !ok {
		pluginkit.Register(kind, func() (int, error) { return 1, nil })
	}
	business := Failure("run agent", Silent(0))
	err := build.WithRoot[int](context.Background(), map[string]any{"main": map[string]any{"use": kind}}, "main", func(context.Context, int) error { return business })
	if got := UnwrapOperation(err, "main", kind); got != business {
		t.Fatal("lost direct terminal", got)
	}
	if got := UnwrapOperation(err, "bootstrap", kind); got != err {
		t.Fatal("unwrapped unrelated scope")
	}
	if !errors.Is(err, business) || business.(*Error).CancellationOnly() {
		t.Fatal("changed frozen failure")
	}
}

func TestOrdinaryMainErrorKeepsOperationDiagnostics(t *testing.T) {
	const kind = "test/terminal-ordinary"
	if _, ok := pluginkit.Lookup(kind); !ok {
		pluginkit.Register(kind, func() (int, error) { return 1, nil })
	}
	for _, cause := range []error{errors.New("business failure"), context.Canceled} {
		err := build.WithRoot[int](context.Background(), map[string]any{"main": map[string]any{"use": kind}}, "main", func(context.Context, int) error { return cause })
		if got := UnwrapOperation(err, "main", kind); got != err || !errors.Is(got, cause) {
			t.Fatalf("lost operation: %v", got)
		}
	}
}
