//go:build integration

package ingestion_test

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/ingestion"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
	"github.com/repoorbit/repoorbit/backend/internal/repositories"
	"github.com/repoorbit/repoorbit/backend/internal/testutil"
)

// The metadata refresh and private cleanup are CheckOne callers in this package. Their fake-server request counts are
// recorded cold (a new repositories.Service) and warm (the same Service again, with a TTL that would serve a read), with
// one installation and with several.
func TestCheckOneCallersRequestCounts(t *testing.T) {
	for _, tc := range []struct {
		name          string
		installations []int64
	}{
		{name: "one installation", installations: []int64{9}},
		{name: "many installations", installations: []int64{9, 10, 11}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			ctx := context.Background()
			uid := e.signIn("alice")
			repoID := e.gh.AddRepo("alice", "private", true)
			other := e.gh.AddRepo("alice", "other", true)
			for i, id := range tc.installations {
				if i == 0 {
					e.gh.Install("alice", id, repoID)
				} else {
					e.gh.Install("alice", id, other)
				}
			}
			e.store(uid, repoID, true)
			newAccess := func() *repositories.Service {
				return &repositories.Service{Queries: e.repo.Queries, Pool: e.pool, GitHub: e.ghc, TokenSource: e.auth, TTL: time.Hour}
			}
			e.deps.Access = newAccess()
			// Cold, the visible-set fetch discovers the installations and so bumps the fence it snapshotted: it fetches
			// again. The refresh's own metadata read is the one /repositories/{id} request; the check finds the
			// repository in the visible set.
			// Discovering the installations advances the access fence, so the cold refresh retries; the warm one commits.
			for i, phase := range []string{"cold", "warm"} {
				refresh := func() {
					err := e.run(e.fence(), repoID)
					var deferred *jobs.Defer
					if phase == "cold" && errors.As(err, &deferred) && deferred.Reason == ingestion.CodeAccessMoved {
						return
					}
					if err != nil {
						t.Fatalf("refresh %s: %v", phase, err)
					}
				}
				testutil.CheckAccessHits(t, e.gh, "refresh "+phase, repoID, tc.installations, 2-i, 1, refresh)
			}

			if _, err := e.pool.Exec(ctx, `INSERT INTO installations(user_id,installation_id,account_login) VALUES($1,$2,'alice') ON CONFLICT DO NOTHING`, uid, tc.installations[0]); err != nil {
				t.Fatal(err)
			}
			if _, err := e.pool.Exec(ctx, `INSERT INTO write_operations(user_id,repository_id,idempotency_key,kind,request_hash,draft,state,outcome) VALUES($1,$2,'k','create','\x00','{"title":"t"}','failed','{"issue":{"number":1}}')`, uid, repoID); err != nil {
				t.Fatal(err)
			}
			e.deps.AppKey = &rsa.PrivateKey{}
			cleanup := func() {
				if _, err := e.pool.Exec(ctx, `INSERT INTO activity_cleanup(repository_id) VALUES($1) ON CONFLICT DO NOTHING`, repoID); err != nil {
					t.Fatal(err)
				}
				inventory := map[int64][]int64{tc.installations[0]: {repoID}}
				e.deps.Inventory = &inventories{results: []map[int64][]int64{inventory, inventory}}
				if err := e.deps.CleanupPrivate(ctx, jobs.Job{Key: fmt.Sprintf("repo:%d", repoID)}, e.fence()); err != nil {
					t.Fatalf("cleanup: %v", err)
				}
			}
			// The repository is in the visible set, so the check never asks GitHub for it by ID.
			e.deps.Access = newAccess()
			for _, phase := range []string{"cold", "warm"} {
				testutil.CheckAccessHits(t, e.gh, "cleanup "+phase, repoID, tc.installations, 1, 0, cleanup)
			}
		})
	}
}
