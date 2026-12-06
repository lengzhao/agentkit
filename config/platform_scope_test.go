package config_test

import (
	"github.com/lengzhao/agentkit/config"
	"strings"
	"testing"
)

func TestResolvedPlatformScopeValidation(t *testing.T) {
	for _, tc := range []struct {
		name, runner, leaf string
		wantErr            bool
	}{
		{"defaults", "", "", false},
		{"thread match", "thread", "sessionScope: thread", false},
		{"mismatch", "thread", "sessionScope: channel", true},
		{"omitted platform defaults channel", "thread", "", true},
		{"blank override falls back", "thread", "sessionScope: thread, runnerSessionScope: '  '", false},
		{"override wins", "thread", "sessionScope: channel, runnerSessionScope: thread", false},
		{"override mismatch", "channel", "sessionScope: channel, runnerSessionScope: user", true},
		{"invalid scope", "channel", "sessionScope: typo", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, kind := range []string{"lark", "feishu", "slack"} {
				base := []byte("runner.default:\n  use: runner\n  config: {sessionScope: '" + tc.runner + "'}\n  deps:\n    platform:\n      use: platform/multiplex\n      deps:\n        platforms:\n          - leaf\nleaf:\n  use: platform/" + kind + "\n  config: {" + tc.leaf + "}\n")
				_, err := config.ResolveYAML(".", base)
				if (err != nil) != tc.wantErr {
					t.Fatalf("%s error=%v wantErr=%v", kind, err, tc.wantErr)
				}
				if err != nil && (!strings.Contains(err.Error(), "scope") || !strings.Contains(err.Error(), "leaf")) {
					t.Fatalf("unhelpful error: %v", err)
				}
			}
		})
	}
}

func TestPlatformScopeValidationUsesFinalGraph(t *testing.T) {
	base := []byte(`runner.default:
  use: runner
  config: {sessionScope: thread}
  deps:
    platform: mux
mux:
  use: platform/multiplex
  deps: {platforms: [leaf, disabled]}
template:
  use: platform/lark
  config: {runnerSessionScope: channel}
leaf:
  extends: template
disabled:
  use: platform/slack
  config: {sessionScope: user}
unreachable:
  use: platform/feishu
  config: {sessionScope: user}
`)
	overlay := []byte("leaf:\n  config: {runnerSessionScope: thread}\ndisabled: null\n")
	if _, err := config.ResolveYAML(".", base, overlay); err != nil {
		t.Fatal(err)
	}
	bad := []byte("leaf:\n  config: {runnerSessionScope: user}\ndisabled: null\n")
	if _, err := config.ResolveYAML(".", base, bad); err == nil {
		t.Fatal("overlay mismatch accepted")
	}
}

func TestInlinePlatformScopeMismatch(t *testing.T) {
	_, err := config.ResolveYAML(".", []byte(`runner.default:
  use: runner
  deps:
    platform:
      use: platform/lark
      config: {runnerSessionScope: user}
`))
	if err == nil || !strings.Contains(err.Error(), "runner.default.deps.platform") {
		t.Fatalf("error=%v", err)
	}
}

func TestPlatformScopeDependencyRepresentations(t *testing.T) {
	for _, tc := range []struct {
		name, platform, platforms, scope string
		wantErr                          bool
	}{
		{"scalar multiplex list", "mux", "leaf", "thread", false},
		{"scalar multiplex mismatch", "mux", "leaf", "channel", true},
		{"single-element platform list", "[leaf]", "leaf", "thread", false},
		{"inline singleton platform list", "[{use: platform/lark, config: {sessionScope: thread}}]", "leaf", "thread", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte("runner.default:\n  use: runner\n  config: {sessionScope: thread}\n  deps: {platform: " + tc.platform + "}\nmux:\n  use: platform/multiplex\n  deps: {platforms: " + tc.platforms + "}\nleaf:\n  use: platform/lark\n  config: {sessionScope: " + tc.scope + "}\n")
			_, err := config.ResolveYAML(".", raw)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error=%v wantErr=%v", err, tc.wantErr)
			}
		})
	}
}
