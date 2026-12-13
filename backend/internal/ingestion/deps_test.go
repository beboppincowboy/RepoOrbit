package ingestion

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
	"github.com/repoorbit/repoorbit/backend/internal/repositories"
)

type stubTokens struct{}

func (stubTokens) AccessToken(context.Context, int64) (string, error) { return "", nil }
func (stubTokens) Revoke(context.Context, int64) error                { return nil }

type stubAccess struct{}

func (stubAccess) CheckOne(context.Context, int64, int64, bool) repositories.Decision {
	return repositories.Decision{}
}

// A worker missing a required collaborator fails Validate at startup; issue timelines alone are optional.
func TestValidateRequiresEveryGitHubSourceButTimelines(t *testing.T) {
	gh := githubapp.New("cid", "secret", "http://github.test", "http://api.github.test", "http://app.test/cb")
	complete := func() *Deps {
		return &Deps{Pool: &pgxpool.Pool{}, GitHub: gh, Tokens: stubTokens{}, Access: stubAccess{}, Clock: jobs.SystemClock{}, Sources: GitHubSources(gh)}
	}
	missing := complete()
	missing.Sources = GitHubSources(nil)
	if missing.Validate() == nil {
		t.Fatal("nil GitHub client passed validation")
	}
	if err := complete().Validate(); err != nil {
		t.Fatalf("complete deps: %v", err)
	}
	d := complete()
	d.IssueTimelines = nil
	if err := d.Validate(); err != nil {
		t.Fatalf("issue timelines are optional: %v", err)
	}
	for name, clear := range map[string]func(*Deps){
		"Pool":         func(d *Deps) { d.Pool = nil },
		"GitHub":       func(d *Deps) { d.GitHub = nil },
		"Tokens":       func(d *Deps) { d.Tokens = nil },
		"Access":       func(d *Deps) { d.Access = nil },
		"Clock":        func(d *Deps) { d.Clock = nil },
		"RepoAccess":   func(d *Deps) { d.RepoAccess = nil },
		"Issues":       func(d *Deps) { d.Issues = nil },
		"PullRequests": func(d *Deps) { d.PullRequests = nil },
		"Reviews":      func(d *Deps) { d.Reviews = nil },
		"Releases":     func(d *Deps) { d.Releases = nil },
		"IssueEvents":  func(d *Deps) { d.IssueEvents = nil },
		"Comments":     func(d *Deps) { d.Comments = nil },
		"Delivery":     func(d *Deps) { d.Delivery = nil },
		"StatusLabels": func(d *Deps) { d.StatusLabels = nil },
	} {
		d := complete()
		clear(d)
		if err := d.Validate(); err == nil || !strings.HasSuffix(err.Error(), " "+name) {
			t.Errorf("without %s: Validate() = %v", name, err)
		}
	}
}
