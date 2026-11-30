package configcommand_test

import (
	"bytes"
	"context"
	"errors"
	"github.com/lengzhao/pluginkit/build"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/lengzhao/agentkit/plugins"
	"github.com/lengzhao/agentkit/runtime/application/terminal"
	configcommand "github.com/lengzhao/agentkit/runtime/command/config"
	"github.com/lengzhao/pluginkit/app/launch"
)

func TestConfigCommandsReturnLegacyResultsAndBorrowStreams(t *testing.T) {
	for _, tc := range []struct {
		args        []string
		code        int
		out, stderr string
	}{
		{nil, 2, "", "usage:"},
		{[]string{"unknown"}, 2, "", "unknown config command"},
		{[]string{"dump", "--help"}, 0, "", "usage: agent config dump"},
		{[]string{"describe"}, 2, "", "usage: agent config describe"},
		{[]string{"describe", "runner"}, 0, "kind: runner", ""},
		{[]string{"scaffold", "runner"}, 0, "runner.default:", ""},
		{[]string{"validate", "--help"}, 0, "", "usage: agent config validate"},
	} {
		t.Run(strings.Join(tc.args, "/"), func(t *testing.T) {
			var out, stderr bytes.Buffer
			err := configcommand.Execute(context.Background(), launch.Invocation{Args: tc.args, Out: &out, Err: &stderr})
			code := 0
			if err != nil {
				var e *terminal.Error
				if !errors.As(err, &e) {
					t.Fatal(err)
				}
				code = e.Code
			}
			if code != tc.code || !strings.Contains(out.String(), tc.out) || !strings.Contains(stderr.String(), tc.stderr) {
				t.Fatalf("code=%d out=%q err=%q result=%v", code, &out, &stderr, err)
			}
			if tc.out == "" && out.Len() != 0 {
				t.Fatal("help/error wrote stdout", &out)
			}
		})
	}
}

func TestValidationFailureRetainsCauseAndPrintsOnce(t *testing.T) {
	base := filepath.Join(t.TempDir(), "base.yaml")
	if err := os.WriteFile(base, []byte("runner.default: {use: runner/missing-validation-fixture}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	err := configcommand.Execute(context.Background(), launch.Invocation{Args: []string{"validate", "-base", base, "-config", ""}, Err: &stderr})
	var detail *build.Error
	if !errors.As(err, &detail) {
		t.Fatalf("validation cause lost: %v", err)
	}
	before := stderr.String()
	if code := terminal.Report(err, &stderr); code != 1 || stderr.String() != before || !strings.Contains(before, "config invalid:") {
		t.Fatalf("duplicate diagnostic or wrong result: %d %q", code, &stderr)
	}
}
