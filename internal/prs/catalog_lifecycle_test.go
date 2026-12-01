package prs

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

func TestCatalogDefaultBranchLifecyclePrecedence(t *testing.T) {
	// Control observation clocks at aggregation, rather than relying on Load's clock.
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	def, feature := catalogDefaultAndFeature("main")
	closed := catalogPR("up/r", 1, "fork/r", "main", "CLOSED")
	closed.CreatedAt, closed.CompletedAt = timingCreated, timingChanged
	closed.Checks = []Check{{Name: "CI", Conclusion: "FAILURE"}}
	closed.GroupTiming = &GroupTiming{Group: GroupCancelled, Since: timingChanged}
	open := closed
	open.Title, open.State, open.CompletedAt = "Reopened PR", "OPEN", ""
	open.Checks, open.ChecksComplete, open.FeedbackComplete = nil, true, true
	open.GroupTiming = &GroupTiming{Group: GroupInReview, Since: "2025-03-01T00:00:00Z"}
	for _, tc := range []struct {
		name        string
		winner, old PullRequest
		checkouts   []Checkout
		links       []Link
	}{
		{"closed default suppressed", closed, open, []Checkout{def}, nil},
		{"closed feature retained", closed, open, []Checkout{def, feature}, feature.Links},
		{"reopened default retained", open, closed, []Checkout{def}, def.Links},
	} {
		for _, source := range []string{"mine", "branch"} {
			for _, newerRevision := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/newerRevision=%v", tc.name, source, newerRevision), func(t *testing.T) {
					winner, old := tc.winner, tc.old
					winner.UpdatedAt, old.UpdatedAt = timingChanged, timingChanged
					winnerAt, oldAt := now, now.Add(-time.Minute)
					if newerRevision {
						winner.UpdatedAt = "2025-03-01T00:00:00Z"
						winnerAt, oldAt = oldAt, winnerAt
					}
					mine, branch, mineAt, branchAt := winner, old, winnerAt, oldAt
					if source == "branch" {
						mine, branch, mineAt, branchAt = old, winner, oldAt, winnerAt
					}
					queries := checkoutQueries(tc.checkouts)
					results := map[string]branchResult{queries[0].key(): {prs: []PullRequest{branch}, observedAt: branchAt}}
					got := assembleCatalog([]PullRequest{mine}, mineAt, tc.checkouts, queries, results, nil)
					want := []PullRequest{}
					if tc.links != nil {
						winner.Links = tc.links
						want = append(want, winner)
					}
					if !reflect.DeepEqual(got.PRs, want) {
						t.Fatalf("lifecycle winner or links: got %+v; want %+v", got.PRs, want)
					}
				})
			}
		}
	}
}
