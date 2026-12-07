package ingress

// MetadataEventDelivery identifies trusted platform event delivery metadata in
// TurnEnvelope.Metadata. External payload fields must never be copied here as
// routing instructions. Absence preserves legacy inbound behavior.
const MetadataEventDelivery = "eventDelivery"

// EventDelivery describes one automatic event submitted through the existing
// MessageEvent/inbox path. Source identity and return address remain in Envelope.
type EventDelivery struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
	// ExplicitAgent makes Envelope.AgentID authoritative instead of a fallback
	// after stored binds. A nonempty AgentID is required; unknown targets fail.
	ExplicitAgent bool `json:"explicitAgent,omitempty"`
	// AllowInteraction can retain, but never elevate, platform interaction ability.
	// The default prevents automatic events from waiting for human input.
	AllowInteraction bool `json:"allowInteraction,omitempty"`
}
