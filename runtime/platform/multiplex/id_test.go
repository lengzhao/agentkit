package multiplex

import (
	"context"
	"testing"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/pluginkit/build"
)

type idStub struct {
	id string
}

func (s idStub) PlatformID() string { return s.id }

func (s idStub) Receive(context.Context) (agentkit.MessageEvent, error) {
	panic("unused")
}

func (s idStub) Send(context.Context, agentkit.OutboundEvent) error {
	panic("unused")
}

func TestAssignPlatformIDsUsesLeafPlatformID(t *testing.T) {
	t.Parallel()

	got, err := assignPlatformIDs([]agentkit.Platform{
		idStub{id: "cli"},
		idStub{id: "timer"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("len=%d, want 2", len(got))
	}
	if _, ok := got["cli"]; !ok {
		t.Fatalf("missing cli: %#v", got)
	}
	if _, ok := got["timer"]; !ok {
		t.Fatalf("missing timer: %#v", got)
	}
}

func TestAssignPlatformIDsDisambiguatesDuplicates(t *testing.T) {
	t.Parallel()

	got, err := assignPlatformIDs([]agentkit.Platform{
		idStub{id: "timer"},
		idStub{id: "timer"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("len=%d, want 2", len(got))
	}
	if _, ok := got["timer"]; !ok {
		t.Fatalf("missing timer: %#v", got)
	}
	if _, ok := got["timer1"]; !ok {
		t.Fatalf("missing timer1: %#v", got)
	}
}

func TestAssignPlatformIDsRejectsMissingIdentifier(t *testing.T) {
	t.Parallel()

	_, err := assignPlatformIDs([]agentkit.Platform{&Platform{}})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestPlatformNamesFollowGraphIdentity(t *testing.T) {
	a, b, other := &idStub{id: "same"}, &idStub{id: "same"}, &idStub{id: "unused"}
	instances := []build.TypedInstance[agentkit.Platform]{{ID: "platform.b", Value: b}, {ID: "platform.extra", Value: other}, {ID: "platform.a", Value: a}}
	for _, leaves := range [][]agentkit.Platform{{a, b}, {b, a}, {a}} {
		raw, err := New(Config{}, Deps{Platforms: leaves})
		if err != nil {
			t.Fatal(err)
		}
		m := raw.(*Platform)
		if err := m.SetContributions(instances); err != nil {
			t.Fatal(err)
		}
		if len(m.platforms) != len(leaves) || m.platforms["a"] != a || !m.active["a"] || len(leaves) == 2 && m.platforms["b"] != b {
			t.Fatalf("wrong identities: %v", m.platforms)
		}
	}
	raw, _ := New(Config{}, Deps{Platforms: []agentkit.Platform{a, b}})
	instances[0].ID = "a"
	if err := raw.(*Platform).SetContributions(instances); err == nil {
		t.Fatal("accepted colliding IDs")
	}
}
