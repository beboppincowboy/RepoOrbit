//go:build integration

package testutil

import (
	"fmt"
	"testing"

	"github.com/repoorbit/repoorbit/backend/internal/githubapp/fake"
)

// CheckAccessHits measures just the access endpoints. A listing includes every installation's repositories.
func CheckAccessHits(t *testing.T, gh *fake.Server, name string, repoID int64, installations []int64, listings, byID int, run func()) {
	t.Helper()
	want := map[string]int{"/user/repos": listings, "/user/installations": listings, fmt.Sprintf("/repositories/%d", repoID): byID}
	for _, id := range installations {
		want[fmt.Sprintf("/user/installations/%d/repositories", id)] = listings
	}
	before := make(map[string]int, len(want))
	for path := range want {
		before[path] = gh.Hits(path)
	}
	run()
	for path, count := range want {
		if got := gh.Hits(path) - before[path]; got != count {
			t.Errorf("%s: %s got %d requests, want %d", name, path, got, count)
		}
	}
}
