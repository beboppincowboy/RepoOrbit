//go:build integration

package ingestion_test

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/githubapp/fake"
	"github.com/repoorbit/repoorbit/backend/internal/ingestion"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
	"github.com/repoorbit/repoorbit/backend/internal/repositories"
)

// accessHits runs f and returns how many fake GitHub requests it made to each access-check endpoint.
func accessHits(gh *fake.Server, repoID int64, installations []int64, f func()) map[string]int {
	paths := []string{"/user/repos", "/user/installations", fmt.Sprintf("/repositories/%d", repoID)}
	for _, id := range installations {
		paths = append(paths, fmt.Sprintf("/user/installations/%d/repositories", id))
	}
	before := map[string]int{}
	for _, p := range paths {
		before[p] = gh.Hits(p)
	}
	f()
	out := map[string]int{}
	for _, p := range paths {
		out[p] = gh.Hits(p) - before[p]
	}
	return out
}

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
			e.deps.Access = &repositories.Service{Queries: e.repo.Queries, Pool: e.pool, GitHub: e.ghc, TokenSource: e.auth, TTL: time.Hour}
			// listings visible-set fetches (each lists /user/repos, /user/installations and every installation's
			// repositories) plus byID reads of /repositories/{id}.
			want := func(listings, byID int) map[string]int {
				m := map[string]int{"/user/repos": listings, "/user/installations": listings, fmt.Sprintf("/repositories/%d", repoID): byID}
				for _, id := range tc.installations {
					m[fmt.Sprintf("/user/installations/%d/repositories", id)] = listings
				}
				return m
			}
			// Cold, the visible-set fetch discovers the installations and so bumps the fence it snapshotted: it fetches
			// again. The refresh's own metadata read is the one /repositories/{id} request; the check finds the
			// repository in the visible set.
			wantRefresh := map[string]map[string]int{"cold": want(2, 1), "warm": want(1, 1)}
			// Discovering the installations advances the access fence, so the cold refresh retries; the warm one commits.
			for _, phase := range []string{"cold", "warm"} {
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
				if got, w := accessHits(e.gh, repoID, tc.installations, refresh), wantRefresh[phase]; !maps.Equal(got, w) {
					t.Errorf("refresh %s: hits = %v, want %v", phase, got, w)
				}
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
			wantCleanup := want(1, 0)
			for _, phase := range []string{"cold", "warm"} {
				if got := accessHits(e.gh, repoID, tc.installations, cleanup); !maps.Equal(got, wantCleanup) {
					t.Errorf("cleanup %s: hits = %v, want %v", phase, got, wantCleanup)
				}
			}
		})
	}
}
