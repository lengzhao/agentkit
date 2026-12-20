package acpremote

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	capsandbox "github.com/lengzhao/agentkit/cap/sandbox"
	"github.com/lengzhao/agentkit/runtime/rctx"
)

// AccountConfig binds a turn to a hosted account directory: the turn names an
// account (turn metadata MetadataKey), the CLI runs with Env pointed at
// Root/<account> and, when sandboxed, sees only that one account directory.
// Turns that name no account keep the plain Env.
type AccountConfig struct {
	// Root holds one directory per account (created 0700). Absolute, or ~/...
	// Empty disables account binding.
	Root string `json:"root,omitempty"`
	// MetadataKey is the turn metadata key naming the account; default "accountRef".
	MetadataKey string `json:"metadataKey,omitempty"`
	// Env is applied over Env (and login env) for turns with an account;
	// "{dir}" in a value is replaced by the account directory,
	// e.g. CODEX_HOME: "{dir}/codex".
	Env map[string]string `json:"env,omitempty"`
}

const defaultAccountMetadataKey = "accountRef"

// accountRefPattern keeps a ref a single safe path segment.
var accountRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func (c AccountConfig) enabled() bool { return strings.TrimSpace(c.Root) != "" }

func (c AccountConfig) validate() error {
	if !c.enabled() {
		if len(c.Env) > 0 || c.MetadataKey != "" {
			return fmt.Errorf("agent/acp-remote account requires root")
		}
		return nil
	}
	root := strings.TrimSpace(c.Root)
	if !filepath.IsAbs(root) && !strings.HasPrefix(root, "~/") {
		return fmt.Errorf("agent/acp-remote account.root %q: want an absolute path or ~/...", c.Root)
	}
	if len(c.Env) == 0 {
		return fmt.Errorf("agent/acp-remote account.env is required: the CLI must be pointed at the account directory")
	}
	return nil
}

// turnAccount is the account a turn runs with; zero when it names none.
type turnAccount struct {
	ref string
	dir string
	env map[string]string
}

// accountFor resolves the account named by the turn in ctx and makes sure its
// directory exists (0700).
func (c AccountConfig) accountFor(ctx context.Context) (turnAccount, error) {
	if !c.enabled() {
		return turnAccount{}, nil
	}
	key := c.MetadataKey
	if key == "" {
		key = defaultAccountMetadataKey
	}
	ref, _ := rctx.EnvelopeFromContext(ctx).Metadata[key].(string)
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return turnAccount{}, nil
	}
	if !accountRefPattern.MatchString(ref) || strings.Contains(ref, "..") {
		return turnAccount{}, fmt.Errorf("acp-remote: invalid account ref %q", ref)
	}
	root := strings.TrimSpace(c.Root)
	if rest, ok := strings.CutPrefix(root, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return turnAccount{}, fmt.Errorf("acp-remote: account root: %w", err)
		}
		root = filepath.Join(home, rest)
	}
	dir := filepath.Join(root, ref)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return turnAccount{}, fmt.Errorf("acp-remote: account root: %w", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return turnAccount{}, fmt.Errorf("acp-remote: account dir: %w", err)
	}
	env := make(map[string]string, len(c.Env))
	for k, v := range c.Env {
		v = strings.ReplaceAll(v, "{dir}", dir)
		// The CLI creates files under these paths but not their parents.
		if strings.HasPrefix(v, dir+string(filepath.Separator)) {
			if err := os.MkdirAll(v, 0o700); err != nil {
				return turnAccount{}, fmt.Errorf("acp-remote: account env %s: %w", k, err)
			}
		}
		env[k] = v
	}
	return turnAccount{ref: ref, dir: dir, env: env}, nil
}

// apply returns ctx with the account directory bound into the sandbox view
// and base env overlaid with the account env.
func (t turnAccount) apply(ctx context.Context, base map[string]string) (context.Context, map[string]string) {
	if t.ref == "" {
		return ctx, base
	}
	env := make(map[string]string, len(base)+len(t.env))
	for k, v := range base {
		env[k] = v
	}
	for k, v := range t.env {
		env[k] = v
	}
	return capsandbox.WithBinds(ctx, capsandbox.Bind{Path: t.dir, Writable: true}), env
}
