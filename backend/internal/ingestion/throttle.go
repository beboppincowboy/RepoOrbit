package ingestion

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/repoorbit/repoorbit/backend/internal/db"
	"github.com/repoorbit/repoorbit/backend/internal/platform"
)

// credentialThrottledUntil is the time before which no job may use userID's credential, or the zero time when it is
// not rate limited. Reads the database; a nil q (no throttle store) and read errors mean "not throttled", since the
// GitHub response will rate limit the call again and defer it.
func credentialThrottledUntil(ctx context.Context, q *db.Queries, userID int64) time.Time {
	if q == nil {
		return time.Time{}
	}
	t, err := q.GetCredentialThrottle(ctx, userID)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			slog.Error("ingestion: read credential throttle", "error_class", platform.ErrorClass(err))
		}
		return time.Time{}
	}
	return t.Time
}

// throttleCredential records that userID's credential is rate limited until `until` (never shortening an existing
// pause). Best effort: a lost write costs one extra GitHub call, which is rate limited and deferred again.
func throttleCredential(ctx context.Context, q *db.Queries, userID int64, until time.Time) {
	if q == nil {
		return
	}
	if err := q.SetCredentialThrottle(ctx, db.SetCredentialThrottleParams{UserID: userID, RetryAfter: pgtype.Timestamptz{Time: until, Valid: true}}); err != nil {
		slog.Error("ingestion: record credential throttle", "error_class", platform.ErrorClass(err))
	}
}

// earlierRetry keeps the earliest provider deadline across eligible credentials.
func earlierRetry(current, candidate time.Time) time.Time {
	if candidate.IsZero() {
		return current
	}
	if current.IsZero() || candidate.Before(current) {
		return candidate
	}
	return current
}
