//go:build integration

package issues_test

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/repoorbit/repoorbit/backend/internal/issues"
)

func TestIssueWriteHandlersCountOutcomes(t *testing.T) {
	e := setup(t)
	reg := prometheus.NewRegistry()
	e.issues.Metrics = issues.NewMetrics(reg)
	alice := e.signIn("alice")
	repo := e.repo("alice", "app", false)
	if resp, _ := alice.send(create(repo), "metrics-create", `{"title":"One"}`); resp.StatusCode != 201 {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	if resp, _ := alice.send(changes(repo, e.gh.Issues(repo)[0].Number), "metrics-update", `{"state":"closed"}`); resp.StatusCode >= 300 {
		t.Fatalf("update: %d %s", resp.StatusCode, alice.body(resp))
	}
	want := `# HELP repoorbit_issue_writes_total Issue write outcomes by kind.
# TYPE repoorbit_issue_writes_total counter
repoorbit_issue_writes_total{kind="create",outcome="succeeded"} 1
repoorbit_issue_writes_total{kind="update",outcome="succeeded"} 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "repoorbit_issue_writes_total"); err != nil {
		t.Fatal(err)
	}
}
