package acp

import "context"

// RuntimePreferences resolves deployment choices from an authenticated host
// binding. A zero revision preserves the adapter's original configuration.
// Implementations must not read model choices from user messages.
type RuntimePreferences interface {
	Preferences(context.Context, string) (RuntimeChoice, error)
	ObservePreferences(context.Context, RuntimeChoice, RuntimeObservation) error
}

type RuntimeChoice struct {
	Revision      int64
	Model, Effort string
}
type RuntimeObservation struct {
	Model, Effort   string
	Models, Efforts []string
	Confirmed       bool
}
