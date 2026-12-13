//go:build integration

package issues_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/testutil"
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
			now := time.Now()
			e.issues.Access.Now = func() time.Time { return now }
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
			for _, step := range []struct {
				name     string
				listings int
				f        func()
			}{
				// Cold, the listing discovers the installations, which bumps the fence it snapshotted, so it lists again.
				{"capabilities cold", 2, func() {
					if r := alice.do("GET", fmt.Sprintf("/api/repositories/%d/issue-capabilities", repoID), "", nil); r.StatusCode != http.StatusOK {
						t.Fatalf("capabilities: %d", r.StatusCode)
					}
				}},
				// A cached read within the TTL asks GitHub nothing.
				{"capabilities warm", 0, func() {
					if r := alice.do("GET", fmt.Sprintf("/api/repositories/%d/issue-capabilities", repoID), "", nil); r.StatusCode != http.StatusOK {
						t.Fatalf("capabilities: %d", r.StatusCode)
					}
				}},
				{"create cold", 1, func() {
					now = now.Add(time.Hour)
					if r, _ := alice.send(fmt.Sprintf("/api/repositories/%d/issues", repoID), "k1", `{"title":"one"}`); r.StatusCode >= 300 {
						t.Fatalf("create: %d", r.StatusCode)
					}
				}},
				{"create warm", 1, func() {
					if r, _ := alice.send(fmt.Sprintf("/api/repositories/%d/issues", repoID), "k2", `{"title":"two"}`); r.StatusCode >= 300 {
						t.Fatalf("create: %d", r.StatusCode)
					}
				}},
			} {
				testutil.CheckAccessHits(t, e.gh, step.name, repoID, tc.installations, step.listings, 0, step.f)
			}
		})
	}
}
