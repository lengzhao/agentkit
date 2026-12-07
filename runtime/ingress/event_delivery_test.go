package ingress

import (
	"encoding/json"
	"testing"

	"github.com/lengzhao/agentkit"
	capingress "github.com/lengzhao/agentkit/cap/ingress"
)

func TestEventDeliverySnapshotAndJSON(t *testing.T) {
	original := agentkit.MessageEvent{Envelope: agentkit.TurnEnvelope{Metadata: map[string]any{"existing": "value"}}}
	marked := WithEventDelivery(original, capingress.EventDelivery{Type: "changed", ID: "e1", ExplicitAgent: true})
	if _, ok := original.Envelope.Metadata[capingress.MetadataEventDelivery]; ok {
		t.Fatal("stamping mutated caller metadata")
	}
	data, err := json.Marshal(marked)
	if err != nil {
		t.Fatal(err)
	}
	var restored agentkit.MessageEvent
	if err = json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	delivery, err := EventDeliveryFrom(restored.Envelope.Metadata)
	if err != nil || delivery == nil || delivery.Type != "changed" || delivery.ID != "e1" || !delivery.ExplicitAgent {
		t.Fatalf("delivery=%+v err=%v", delivery, err)
	}
	if marked.Envelope.Metadata[agentkit.MetadataQueueTurn] != true {
		t.Fatal("new event not queued")
	}
}
func TestMalformedEventDeliveryRejected(t *testing.T) {
	for _, raw := range []any{nil, "event", map[string]any{}, map[string]any{"type": "changed", "explicitAgent": "true"}} {
		if _, err := EventDeliveryFrom(map[string]any{capingress.MetadataEventDelivery: raw}); err == nil {
			t.Fatalf("accepted %#v", raw)
		}
	}
}
