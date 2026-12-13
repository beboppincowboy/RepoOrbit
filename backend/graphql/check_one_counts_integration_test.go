//go:build integration

package graph

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"
)

// The repository resolver runs one fresh CheckOne per query. Its fake-server request counts are recorded cold (first
// query) and warm (again, within a TTL that would serve a read), with one installation and with several.
func TestRepositoryResolverCheckOneRequestCounts(t *testing.T) {
	for _, tc := range []struct {
		name          string
		installations []int64
	}{
		{name: "one installation", installations: []int64{9}},
		{name: "many installations", installations: []int64{9, 10, 11}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEvidenceHarness(t)
			h.repos.TTL = time.Hour
			repoID := h.gh.AddRepo("alice", "secret", true)
			other := h.gh.AddRepo("alice", "other", true)
			for i, id := range tc.installations {
				if i == 0 {
					h.gh.Install("alice", id, repoID)
				} else {
					h.gh.Install("alice", id, other)
				}
			}
			alice := h.signIn("alice")
			query := fmt.Sprintf(`{ repository(id: "%d") { fullName } }`, repoID)
			paths := []string{"/user/repos", "/user/installations", fmt.Sprintf("/repositories/%d", repoID)}
			for _, id := range tc.installations {
				paths = append(paths, fmt.Sprintf("/user/installations/%d/repositories", id))
			}
			want := func(listings int) map[string]int {
				m := map[string]int{"/user/repos": listings, "/user/installations": listings, fmt.Sprintf("/repositories/%d", repoID): 0}
				for _, id := range tc.installations {
					m[fmt.Sprintf("/user/installations/%d/repositories", id)] = listings
				}
				return m
			}
			// Cold, the listing discovers the installations, which bumps the fence it snapshotted, so it lists again; the
			// bump also moves the viewer fence the resolver read before the check, so the cold query is withheld.
			for _, phase := range []struct {
				name, body string
				want       map[string]int
			}{{"cold", `"code":"ACCESS_UNVERIFIED"`, want(2)}, {"warm", `"fullName":"alice/secret"`, want(1)}} {
				before := map[string]int{}
				for _, p := range paths {
					before[p] = h.gh.Hits(p)
				}
				if body := h.run(alice, query); !strings.Contains(body, phase.body) {
					t.Errorf("%s: %s", phase.name, body)
				}
				got := map[string]int{}
				for _, p := range paths {
					got[p] = h.gh.Hits(p) - before[p]
				}
				if !maps.Equal(got, phase.want) {
					t.Errorf("%s: hits = %v, want %v", phase.name, got, phase.want)
				}
			}
		})
	}
}
