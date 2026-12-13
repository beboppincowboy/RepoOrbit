package fake

import (
	"context"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
)

func TestListingsFilterAndOrderByUpdateTime(t *testing.T) {
	s := New("client", "secret")
	s.access["token"] = "alice"
	id := s.AddRepo("alice", "project", false)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	actor := IssueActor{ID: 1, Login: "alice", Type: "User"}
	var pulls []PullRequestFixture
	var issues []IssueFixture
	// IDs 2 and 3 share an update time, so ID breaks the tie.
	for _, v := range []struct {
		id   int64
		hour int
	}{{2, 2}, {1, 1}, {3, 2}} {
		at := base.Add(time.Duration(v.hour) * time.Hour)
		pulls = append(pulls, PullRequestFixture{ID: v.id, Number: v.id, Title: "p", State: "open", HTMLURL: "url", CreatedAt: base, UpdatedAt: at, User: actor})
		issues = append(issues, IssueFixture{ID: v.id, Number: v.id, Title: "i", State: "open", CreatedAt: base, UpdatedAt: at, User: actor})
	}
	s.SetPullRequests(id, pulls...)
	s.SetIssues(id, issues...)
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	c := githubapp.New("", "", "", server.URL, "")
	ctx := context.Background()
	prIDs := func(cursor string) (ids []int64) {
		t.Helper()
		for {
			items, next, err := c.FetchPullRequestsCursor(ctx, "token", "alice/project", cursor)
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range items {
				ids = append(ids, v.ID)
			}
			if cursor = next; cursor == "" {
				return ids
			}
		}
	}
	issueIDs := func(cursor string) (ids []int64) {
		t.Helper()
		for {
			items, next, err := c.FetchIssuesCursor(ctx, "token", "alice/project", cursor, time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range items {
				ids = append(ids, v.ID)
			}
			if cursor = next; cursor == "" {
				return ids
			}
		}
	}
	for _, tc := range []struct {
		name      string
		got, want []int64
	}{
		{"pulls default", prIDs(""), []int64{2, 1, 3}},
		{"pulls desc", prIDs("state=all&sort=updated&direction=desc&per_page=1"), []int64{3, 2, 1}},
		{"pulls asc", prIDs("state=all&sort=updated&direction=asc&per_page=1"), []int64{1, 2, 3}},
		{"issues default", issueIDs(""), []int64{2, 1, 3}},
		{"issues since", issueIDs("state=all&sort=updated&direction=asc&per_page=1&since=2026-01-01T02:00:00Z"), []int64{2, 3}},
	} {
		if !slices.Equal(tc.got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, tc.got, tc.want)
		}
	}
}
