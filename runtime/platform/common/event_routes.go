package common

import (
	"fmt"
	"strings"

	"github.com/lengzhao/agentkit"
)

// EventRoute enables one native business event. An empty AgentID retains the
// existing binding/default routing; a nonempty ID is an explicit event target.
type EventRoute struct {
	AgentID agentkit.AgentID `json:"agentId,omitempty"`
}

// ValidateEventRoutes rejects ambiguous and native-control subscriptions before
// SDK dispatcher registration. Legacy-only configuration is left untouched.
func ValidateEventRoutes(routes map[string]EventRoute, reserved []string) error {
	blocked := make(map[string]bool, len(reserved))
	for _, kind := range reserved {
		blocked[strings.TrimSpace(kind)] = true
	}
	for kind := range routes {
		if strings.TrimSpace(kind) == "" || strings.TrimSpace(kind) != kind {
			return fmt.Errorf("eventRoutes event type must be nonempty without surrounding whitespace")
		}
		if blocked[kind] {
			return fmt.Errorf("eventRoutes %q overlaps a legacy or built-in event route", kind)
		}
	}
	return nil
}
