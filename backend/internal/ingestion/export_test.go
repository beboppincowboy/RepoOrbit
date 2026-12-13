package ingestion

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// ChildCredentialOf exposes which credential's child pool limit a fetch context counts against.
func ChildCredentialOf(ctx context.Context) (string, int64) {
	c, _ := ctx.Value(childCredentialKey{}).(childCredential)
	return c.kind, c.id
}

// PollActivity is the scheduled poll's signal: unlike SignalActivity it forces no child repair.
func PollActivity(ctx context.Context, tx pgx.Tx, repoID int64, now time.Time) error {
	_, err := signalActivity(ctx, tx, repoID, now, false)
	return err
}
