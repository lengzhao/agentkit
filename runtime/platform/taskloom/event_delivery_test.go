package taskloom

import (
	"testing"

	"github.com/lengzhao/agentkit"
	rtingress "github.com/lengzhao/agentkit/runtime/ingress"
)

func TestTaskloomOptionalExplicitAgentAndInstance(t *testing.T) {
	for _, target := range []agentkit.AgentID{"", "worker"} {
		t.Run(string(target), func(t *testing.T) {
			p := newPlatform(Config{AgentID: target}, nil)
			p.SetPlatformInstance("taskloom1")
			event := p.event("task1", "work")
			if event.Envelope.AgentID != target || event.Envelope.Route.Instance != "taskloom1" {
				t.Fatalf("envelope=%+v", event.Envelope)
			}
			marker, err := rtingress.EventDeliveryFrom(event.Envelope.Metadata)
			if err != nil || (marker != nil) != (target != "") {
				t.Fatalf("marker=%+v err=%v", marker, err)
			}
			if marker != nil && (!marker.ExplicitAgent || marker.Type != "task.ready" || marker.AllowInteraction) {
				t.Fatalf("marker=%+v", marker)
			}
		})
	}
}
