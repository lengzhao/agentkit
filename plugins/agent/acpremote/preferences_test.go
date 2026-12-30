package acpremote

import (
	"context"
	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/cap/acp"
	"github.com/lengzhao/agentkit/runtime/acpclient"
	"github.com/lengzhao/agentkit/testing/agenttest"
	"strings"
	"testing"
)

type testPreferences struct {
	choice   acp.RuntimeChoice
	observed acp.RuntimeObservation
}

func (p *testPreferences) Preferences(context.Context, string) (acp.RuntimeChoice, error) {
	return p.choice, nil
}
func (p *testPreferences) ObservePreferences(_ context.Context, _ acp.RuntimeChoice, obs acp.RuntimeObservation) error {
	p.observed = obs
	return nil
}
func TestHostPreferences(t *testing.T) {
	seed, _ := configTestRuntime(t, "claude", "supported")
	provider := &testPreferences{choice: acp.RuntimeChoice{Revision: 1, Model: "opus", Effort: "high"}}
	ag, e := New(seed.cfg, Deps{Workspace: seed.workspace, FS: seed.fs, Telemetry: seed.telemetry, Preferences: provider, SessionRestore: acpclient.NewRestorer(acpclient.StrategyResume)})
	if e != nil {
		t.Fatal(e)
	}
	a := ag.(*Runtime)
	t.Cleanup(func() {
		for _, h := range a.ShutdownHooks() {
			h()
		}
	})
	check := a.Commands()[0]
	for _, name := range []agentkit.SessionID{"swift", "swift", "forge", "swift"} {
		ctx := agenttest.TurnContext(name, "claude")
		provider.choice.Model = "opus"
		if name == "forge" {
			provider.choice.Model = "sonnet"
		}
		out, err := check.CommandExec(ctx, "model")
		if err != nil || !strings.Contains(out, "current: "+provider.choice.Model) || !provider.observed.Confirmed || provider.observed.Model != provider.choice.Model || provider.observed.Effort != "high" {
			t.Fatalf("%v %v %v", out, err, provider.observed)
		}
		releaseSessionBridge(t, a, name)
	}
	provider.choice.Model = "missing"
	if _, e = check.CommandExec(agenttest.TurnContext("denied", "claude"), "model"); e == nil || provider.observed.Confirmed {
		t.Fatal("unexpected fallback")
	}
}

func TestHostPreferenceClearAndCommand(t *testing.T) {
	seed, _ := configTestRuntime(t, "claude", "supported")
	p := &testPreferences{choice: acp.RuntimeChoice{Revision: 1, Model: "opus", Effort: "high"}}
	ag, e := New(seed.cfg, Deps{Workspace: seed.workspace, FS: seed.fs, Telemetry: seed.telemetry, Preferences: p})
	if e != nil {
		t.Fatal(e)
	}
	a := ag.(*Runtime)
	t.Cleanup(func() {
		for _, h := range a.ShutdownHooks() {
			h()
		}
	})
	c := a.Commands()[0]
	ctx := agenttest.TurnContext("same", "claude")
	if _, err := c.CommandExec(ctx, "model sonnet"); err == nil || !strings.Contains(err.Error(), "managed") {
		t.Fatal(err)
	}
	p.choice = acp.RuntimeChoice{Revision: 2}
	if out, err := c.CommandExec(ctx, "model"); err != nil || !strings.Contains(out, "current: sonnet") {
		t.Fatal(out, err)
	}
}

func TestPreferenceInspectionDoesNotConfigureChat(t *testing.T) {
	a, cmd := configTestRuntime(t, "claude", "supported")
	ctx := agenttest.TurnContext("chat", "claude")
	for _, model := range []string{"opus", "unsupported"} {
		obs, err := a.InspectPreferences(ctx, acp.RuntimeChoice{Revision: 1, Model: model, Effort: "high"})
		if (err == nil) != (model == "opus") || obs.Confirmed != (err == nil) || len(obs.Models) < 2 || err == nil && (obs.Model != "opus" || obs.Effort != "high") {
			t.Fatal(obs, err)
		}
	}
	if out, err := cmd.CommandExec(ctx, "model"); err != nil || !strings.Contains(out, "current: sonnet") {
		t.Fatal(out, err)
	}
}

func TestDiscoveryBeforeFirstTurn(t *testing.T) {
	a, _ := configTestRuntime(t, "claude", "supported")
	got, err := a.InspectPreferences(t.Context(), acp.RuntimeChoice{Revision: 1})
	if err != nil || !got.Confirmed || got.Model != "sonnet" || len(got.Models) < 2 {
		t.Fatal(got, err)
	}
	got, err = a.InspectPreferences(t.Context(), acp.RuntimeChoice{Revision: 1, Model: "opus"})
	if err != nil || got.Model != "opus" || len(got.Efforts) == 0 {
		t.Fatal(got, err)
	}
	again, err := a.InspectPreferences(t.Context(), acp.RuntimeChoice{Revision: 1})
	if err != nil || again.Model != "sonnet" {
		t.Fatal(again, err)
	}
}
