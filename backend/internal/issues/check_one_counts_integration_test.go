//go:build integration

package issues_test

import (
	"fmt"
	"maps"
	"net/http"
	"testing"
	"time"
)

// The issue routes reach CheckOne through accessAdapter: capabilities with a cached read (fresh=false) and issue
// creation with a fenced fresh check. Their fake-server request counts are recorded cold (first call) and warm (again,
// within the TTL), with one installation and with several.
func TestAccessAdapterCheckOneRequestCounts(t *testing.T) {
	for _, tc := range []struct {
		name          string
		installations []int64
	}{
		{name: "one installation", installations: []int64{9}},
		{name: "many installations", installations: []int64{9, 10, 11}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			e.issues.Access.TTL = time.Hour
			repoID := e.repo("alice", "app", true)
			other := e.gh.AddRepo("alice", "other", true)
			for i, id := range tc.installations {
				if i == 0 {
					e.gh.Install("alice", id, repoID)
				} else {
					e.gh.Install("alice", id, other)
				}
			}
			alice := e.signIn("alice")
			hits := func(f func()) map[string]int {
				paths := []string{"/user/repos", "/user/installations", fmt.Sprintf("/repositories/%d", repoID)}
				for _, id := range tc.installations {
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
			// listings visible-set fetches, each listing /user/repos, /user/installations and every installation.
			want := func(listings int) map[string]int {
				m := map[string]int{"/user/repos": listings, "/user/installations": listings, fmt.Sprintf("/repositories/%d", repoID): 0}
				for _, id := range tc.installations {
					m[fmt.Sprintf("/user/installations/%d/repositories", id)] = listings
				}
				return m
			}
			for _, step := range []struct {
				name string
				want map[string]int
				f    func()
			}{
				// Cold, the listing discovers the installations, which bumps the fence it snapshotted, so it lists again.
				{"capabilities cold", want(2), func() {
					if r := alice.do("GET", fmt.Sprintf("/api/repositories/%d/issue-capabilities", repoID), "", nil); r.StatusCode != http.StatusOK {
						t.Fatalf("capabilities: %d", r.StatusCode)
					}
				}},
				// A cached read within the TTL asks GitHub nothing.
				{"capabilities warm", want(0), func() {
					if r := alice.do("GET", fmt.Sprintf("/api/repositories/%d/issue-capabilities", repoID), "", nil); r.StatusCode != http.StatusOK {
						t.Fatalf("capabilities: %d", r.StatusCode)
					}
				}},
				{"create first", want(1), func() {
					if r, _ := alice.send(fmt.Sprintf("/api/repositories/%d/issues", repoID), "k1", `{"title":"one"}`); r.StatusCode >= 300 {
						t.Fatalf("create: %d", r.StatusCode)
					}
				}},
				{"create again", want(1), func() {
					if r, _ := alice.send(fmt.Sprintf("/api/repositories/%d/issues", repoID), "k2", `{"title":"two"}`); r.StatusCode >= 300 {
						t.Fatalf("create: %d", r.StatusCode)
					}
				}},
			} {
				if got := hits(step.f); !maps.Equal(got, step.want) {
					t.Errorf("%s: hits = %v, want %v", step.name, got, step.want)
				}
			}
		})
	}
}
