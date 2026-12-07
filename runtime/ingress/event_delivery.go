// Package ingress adapts trusted platform event inputs to existing envelopes.
package ingress

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lengzhao/agentkit"
	capingress "github.com/lengzhao/agentkit/cap/ingress"
)

// WithEventDelivery stamps adapter-owned metadata without mutating a shared map.
// New events always enter a separate scheduled turn, preserving target identity.
func WithEventDelivery(event agentkit.MessageEvent, delivery capingress.EventDelivery) agentkit.MessageEvent {
	metadata := make(map[string]any, len(event.Envelope.Metadata)+2)
	for k, v := range event.Envelope.Metadata {
		metadata[k] = v
	}
	metadata[capingress.MetadataEventDelivery] = delivery
	metadata[agentkit.MetadataQueueTurn] = true
	event.Envelope.Metadata = metadata
	return event
}

// EventDeliveryFrom supports in-process values and JSON-restored metadata. A
// present but malformed marker is an error, never a legacy/fail-open fallback.
func EventDeliveryFrom(metadata map[string]any) (*capingress.EventDelivery, error) {
	raw, present := metadata[capingress.MetadataEventDelivery]
	if !present {
		return nil, nil
	}
	if raw == nil {
		return nil, fmt.Errorf("eventDelivery must be an object")
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("eventDelivery: %w", err)
	}
	var delivery capingress.EventDelivery
	if err = json.Unmarshal(data, &delivery); err != nil {
		return nil, fmt.Errorf("eventDelivery: %w", err)
	}
	if strings.TrimSpace(delivery.Type) == "" {
		return nil, fmt.Errorf("eventDelivery.type is required")
	}
	return &delivery, nil
}
