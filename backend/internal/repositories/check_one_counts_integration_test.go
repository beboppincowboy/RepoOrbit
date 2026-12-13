//go:build integration

package repositories_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/testutil"
)

// Connect (selection), the activity refresh and Follow each run one fresh CheckOne. Their fake-server request counts
// are recorded cold (first call) and warm (again, within a TTL that would serve a read), with one installation and with
// several.
func TestCheckOneCallersRequestCounts(t *testing.T) {
	for _, tc := range []struct {
		name          string
		installations []int64
	}{
		{name: "one installation", installations: []int64{9}},
		{name: "many installations", installations: []int64{9, 10, 11}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t, time.Hour)
			wireActivity(e)
			private := e.gh.AddRepo("alice", "secret", true)
			other := e.gh.AddRepo("alice", "other", true)
			starred := e.gh.AddRepo("bob", "lib", false)
			for i, id := range tc.installations {
				if i == 0 {
					e.gh.Install("alice", id, private)
				} else {
					e.gh.Install("alice", id, other)
				}
			}
			e.gh.Star("alice", starred)
			alice := e.signIn("alice")
			now := time.Now()
			e.repos.Now = func() time.Time { return now }
			check := func(caller string, repoID int64, coldListings, byID int, f func()) {
				t.Helper()
				now = now.Add(e.repos.TTL)
				testutil.CheckAccessHits(t, e.gh, caller+" cold", repoID, tc.installations, coldListings, byID, f)
				testutil.CheckAccessHits(t, e.gh, caller+" warm", repoID, tc.installations, 1, byID, f)
			}
			// Cold, the listing discovers the installations, which bumps the fence it snapshotted, so it lists again.
			check("connect", private, 2, 0, func() {
				if code := alice.selectRepo(private); code != 200 {
					t.Fatalf("select: %d", code)
				}
			})
			check("activity refresh", private, 1, 0, func() {
				if code, body := refresh(alice, private); code != 202 {
					t.Fatalf("refresh: %d %s", code, body)
				}
			})
			alice.starred("?refresh=1")
			// A public repository outside the visible set is asked for by ID; a fresh check starts a new set, so the
			// warm follow asks again.
			check("follow", starred, 1, 1, func() {
				if code := alice.write("PUT", fmt.Sprintf("/api/repositories/%d/follow", starred)).StatusCode; code != 200 {
					t.Fatalf("follow: %d", code)
				}
			})
		})
	}
}
