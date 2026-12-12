//go:build integration

package main

import (
	"context"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/ingestion"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
	"github.com/repoorbit/repoorbit/backend/internal/testutil"

	"github.com/repoorbit/repoorbit/backend/cmd/internal/processtest"
)

func TestProcess(t *testing.T) {
	processtest.Check(t, start)
}

// Hold a scheduler transaction across cancellation. The pool must still be
// available to finish cleanup before runScheduled hands control back to run.
func TestJoinScheduler(t *testing.T) {
	_, pool := testutil.Database(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	rolledBack := make(chan error, 1)
	err := runScheduled(ctx, ingestion.SchedulerDeps{
		Pool: pool, Worker: &jobs.Worker{Pool: pool}, Clock: jobs.SystemClock{},
		Sleep: func(ctx context.Context, _ time.Duration) error {
			tx, err := pool.Begin(ctx)
			cancel()
			if err != nil {
				rolledBack <- err
				return err
			}
			rolledBack <- tx.Rollback(t.Context())
			return ctx.Err()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-rolledBack:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("worker returned before scheduler transaction cleanup")
	}
}
