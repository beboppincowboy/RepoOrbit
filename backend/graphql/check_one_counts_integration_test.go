//go:build integration

package graph

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/testutil"
)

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
			for _, phase := range []struct {
				name, body string
				listings   int
			}{{"cold", `"code":"ACCESS_UNVERIFIED"`, 2}, {"warm", `"fullName":"alice/secret"`, 1}} {
				testutil.CheckAccessHits(t, h.gh, phase.name, repoID, tc.installations, phase.listings, 0, func() {
					if body := h.run(alice, query); !strings.Contains(body, phase.body) {
						t.Errorf("%s: %s", phase.name, body)
					}
				})
			}
		})
	}
}
