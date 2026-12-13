package githubapp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestListCursorsRequireExplicitUpdatedOrder(t *testing.T) {
	var link string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", link)
		_, _ = w.Write([]byte("[]"))
	}))
	defer server.Close()
	c := New("", "", "", server.URL, "")
	ctx := context.Background()
	for _, tc := range []struct {
		query string
		valid bool
	}{
		{"state=all&per_page=100", true},
		{"state=all&sort=updated&direction=desc", true},
		{"state=all&sort=updated&direction=asc&since=2026-01-01T00:00:00Z", true},
		{"state=all&sort=updated", false},
		{"state=all&direction=desc", false},
		{"state=all&sort=created&direction=desc", false},
		{"state=all&sort=updated&direction=sideways", false},
		{"state=all&sort=updated&direction=desc&since=yesterday", false},
	} {
		query, valid := tc.query, tc.valid
		for _, path := range []string{"pulls", "issues"} {
			fetch := func(cursor string) error {
				if path == "pulls" {
					_, _, err := c.FetchPullRequestsCursor(ctx, "token", "a/b", cursor)
					return err
				}
				_, _, err := c.FetchIssuesCursor(ctx, "token", "a/b", cursor, time.Time{})
				return err
			}
			link = ""
			if err := fetch(query); (err == nil) != valid {
				t.Errorf("%s cursor %q: valid=%v err=%v", path, query, valid, err)
			}
			link = "</repos/a/b/" + path + "?" + query + `&page=2>; rel="next"`
			if err := fetch(""); (err == nil) != valid {
				t.Errorf("%s next link %q: valid=%v err=%v", path, query, valid, err)
			}
		}
	}
}
