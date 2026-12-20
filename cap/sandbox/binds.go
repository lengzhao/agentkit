package sandbox

import "context"

// Bind is an extra host path made visible to one call's sandbox view, on top
// of the configured view (e.g. the account directory a single turn uses).
// Path is a host absolute path, mounted at Target (default: same path).
// Masks (hidePaths, secret files) still win over a Bind.
type Bind struct {
	Path     string
	Target   string
	Writable bool
}

type bindsKey struct{}

// WithBinds returns ctx carrying binds in addition to any already present.
// Implementations apply them to WrapArgv, CheckRead and CheckWrite of calls
// made with that ctx; they never become part of a cached or shared view.
func WithBinds(ctx context.Context, binds ...Bind) context.Context {
	if len(binds) == 0 {
		return ctx
	}
	prev := BindsFromContext(ctx)
	all := make([]Bind, 0, len(prev)+len(binds))
	all = append(all, prev...)
	all = append(all, binds...)
	return context.WithValue(ctx, bindsKey{}, all)
}

// BindsFromContext returns the per-call binds carried by ctx.
func BindsFromContext(ctx context.Context) []Bind {
	if ctx == nil {
		return nil
	}
	b, _ := ctx.Value(bindsKey{}).([]Bind)
	return b
}
