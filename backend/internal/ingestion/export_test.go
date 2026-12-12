package ingestion

import "context"

// ChildCredentialOf exposes which credential's child pool limit a fetch context counts against.
func ChildCredentialOf(ctx context.Context) (string, int64) {
	c, _ := ctx.Value(childCredentialKey{}).(childCredential)
	return c.kind, c.id
}
