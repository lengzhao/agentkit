package acpremote

import (
	"context"
	"crypto/sha256"
	"fmt"

	"github.com/lengzhao/agentkit/runtime/rctx"
)

func (c Config) processScope(ctx context.Context) (string, error) {
	if c.ProcessScopeKey == "" {
		return "", nil
	}
	raw, ok := rctx.EnvelopeFromContext(ctx).Metadata[c.ProcessScopeKey]
	if !ok {
		return "", nil
	}
	value, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("invalid process scope metadata")
	}
	if value == "" {
		return "", nil
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(c.ProcessScopeKey+"\x00"+value))), nil
}
