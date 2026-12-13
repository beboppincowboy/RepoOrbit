//go:build integration

package repositories_test

import (
	"fmt"
	"maps"
	"testing"
	"time"
)

// accessHits runs f and returns how many fake GitHub requests it made to each access-check endpoint for repoID.
func (e *env) accessHits(repoID int64, installations []int64, f func()) map[string]int {
	paths := []string{"/user/repos", "/user/installations", fmt.Sprintf("/repositories/%d", repoID)}
	for _, id := range installations {
		paths = append(paths, fmt.Sprintf("/user/installations/%d/repositories", id))
	}
	before := map[string]int{}
	for _, p := range paths {
		before[p] = e.gh.Hits(p)
	}
	f()
	out := map[string]int{}
	for _, p := range paths {
		out[p] = e.gh.Hits(p) - before[p]
	}
	return out
}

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
			// listings visible-set fetches (each lists /user/repos, /user/installations and every installation's
			// repositories) plus byID reads of /repositories/{id}.
			want := func(repoID int64, listings, byID int) map[string]int {
				m := map[string]int{"/user/repos": listings, "/user/installations": listings, fmt.Sprintf("/repositories/%d", repoID): byID}
				for _, id := range tc.installations {
					m[fmt.Sprintf("/user/installations/%d/repositories", id)] = listings
				}
				return m
			}
			check := func(caller string, repoID int64, wantCold, wantWarm map[string]int, f func()) {
				t.Helper()
				for _, phase := range []struct {
					name string
					want map[string]int
				}{{"cold", wantCold}, {"warm", wantWarm}} {
					if got := e.accessHits(repoID, tc.installations, f); !maps.Equal(got, phase.want) {
						t.Errorf("%s %s: hits = %v, want %v", caller, phase.name, got, phase.want)
					}
				}
			}
			// Cold, the listing discovers the installations, which bumps the fence it snapshotted, so it lists again.
			check("connect", private, want(private, 2, 0), want(private, 1, 0), func() {
				if code := alice.selectRepo(private); code != 200 {
					t.Fatalf("select: %d", code)
				}
			})
			check("activity refresh", private, want(private, 1, 0), want(private, 1, 0), func() {
				if code, body := refresh(alice, private); code != 202 {
					t.Fatalf("refresh: %d %s", code, body)
				}
			})
			alice.starred("?refresh=1")
			// A public repository outside the visible set is asked for by ID; a fresh check starts a new set, so the
			// warm follow asks again.
			check("follow", starred, want(starred, 1, 1), want(starred, 1, 1), func() {
				if code := alice.write("PUT", fmt.Sprintf("/api/repositories/%d/follow", starred)).StatusCode; code != 200 {
					t.Fatalf("follow: %d", code)
				}
			})
		})
	}
}
