package platform

import "context"

type jobKindKey struct{}

// WithJobKind marks ctx as running a job so outbound request metrics can name it. kind must come from a fixed set.
func WithJobKind(ctx context.Context, kind string) context.Context {
	return context.WithValue(ctx, jobKindKey{}, kind)
}

// JobKind is the kind set by WithJobKind, or "none" outside a job.
func JobKind(ctx context.Context) string {
	if kind, ok := ctx.Value(jobKindKey{}).(string); ok {
		return kind
	}
	return "none"
}
