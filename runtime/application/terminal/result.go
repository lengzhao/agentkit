// Package terminal adapts only AgentKit's own startup boundaries to legacy exits.
package terminal

import (
	"fmt"
	"io"
	"log/slog"

	"github.com/lengzhao/pluginkit/build"
)

// Error is an application startup result, not a Runner or cap contract.
type Error struct {
	Code    int
	Phase   string
	Cause   error
	Printed bool
}

func (e *Error) Error() string {
	if e.Cause == nil {
		return fmt.Sprintf("exit %d", e.Code)
	}
	return fmt.Sprintf("%s: %v", e.Phase, e.Cause)
}
func (e *Error) Unwrap() error { return e.Cause }

// A frozen application failure never becomes graceful because Stop cancels later.
func (e *Error) CancellationOnly() bool       { return false }
func Failure(phase string, cause error) error { return &Error{Code: 1, Phase: phase, Cause: cause} }
func Silent(code int) error                   { return &Error{Code: code, Printed: true} }

// UnwrapOperation projects only the operation just called by this adapter.
// Nested business results and any cleanup errors remain intact.
func UnwrapOperation(err error, id, kind string) error {
	op, ok := err.(*build.OperationError)
	if !ok || op == nil || len(op.CleanupErrors()) != 0 {
		return err
	}
	detail, ok := op.PrimaryError().(*build.Error)
	if !ok || detail == nil || detail.Stage != build.StageUse || detail.ID != id || detail.Use != kind {
		return err
	}
	if result, ok := detail.Err.(*Error); ok {
		return result
	}
	return err
}
func Report(err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	result, ok := err.(*Error)
	if !ok {
		fmt.Fprintf(stderr, "error: startup: %v\n", err)
		slog.Error("startup", "err", err)
		return 1
	}
	if !result.Printed && result.Cause != nil {
		fmt.Fprintf(stderr, "error: %s: %v\n", result.Phase, result.Cause)
		slog.Error(result.Phase, "err", result.Cause)
	}
	return result.Code
}
