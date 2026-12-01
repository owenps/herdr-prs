package prs

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestCachedCatalogObservationPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		mineAge, branchAge       time.Duration
		cacheMine, cacheBranch   bool
		branchFails, advanceMine bool
		wantMine                 bool
		closedSource             string
		mineCalls, branchCalls   int
	}{
		{name: "fresh mine beats older TTL-valid branch", cacheBranch: true, branchAge: 20 * time.Second, wantMine: true, mineCalls: 1},
		{name: "fresh mine beats retained failed branch", cacheBranch: true, branchAge: 2 * time.Minute, branchFails: true, wantMine: true, mineCalls: 1, branchCalls: 1},
		{name: "live branch beats older cached mine", cacheMine: true, mineAge: 20 * time.Second, branchCalls: 1},
		{name: "later live mine beats live branch", advanceMine: true, wantMine: true, mineCalls: 1, branchCalls: 1},
		{name: "reopen prefers newest cached mine", cacheMine: true, cacheBranch: true, mineAge: 10 * time.Second, branchAge: 20 * time.Second, wantMine: true},
		{name: "reopen prefers newest cached branch", cacheMine: true, cacheBranch: true, mineAge: 20 * time.Second, branchAge: 10 * time.Second},
		{name: "newer closed mine revision beats later open observation", cacheMine: true, cacheBranch: true, mineAge: 20 * time.Second, branchAge: 10 * time.Second, closedSource: "mine", wantMine: true},
		{name: "newer closed branch revision beats later open observation", cacheMine: true, cacheBranch: true, mineAge: 10 * time.Second, branchAge: 20 * time.Second, closedSource: "branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mine := catalogPR("up/r", 1, "fork/r", "topic", "OPEN")
			mine.Title, mine.UpdatedAt, mine.HeadOID = "authored snapshot", "2026-01-01T00:00:00Z", "head"
			mine.FeedbackComplete, mine.ChecksComplete = true, true
			mine.MergeState, mine.Mergeable, mine.ReviewDecision = "CLEAN", "MERGEABLE", "APPROVED"
			mine.Checks = []Check{{Name: "CI", Status: "COMPLETED", Conclusion: "SUCCESS"}}
			branch := mine
			branch.Title = "branch snapshot"
			branch.Checks = []Check{{Name: "CI", Status: "COMPLETED", Conclusion: "FAILURE"}}
			if tc.closedSource != "" {
				mine.UpdatedAt, branch.UpdatedAt = "2025-12-01T00:00:00Z", "2025-12-01T00:00:00Z"
				closed := &branch
				if tc.closedSource == "mine" {
					closed = &mine
				}
				closed.State, closed.UpdatedAt, closed.CompletedAt = "CLOSED", "2025-12-02T00:00:00Z", "2025-12-02T00:00:00Z"
			}
			q := (branchQuery{"up/r", "topic"}).key()
			g := &cacheGitHub{catalogGitHub: &catalogGitHub{mine: []PullRequest{mine}, branches: map[string][]PullRequest{q: {branch}}}}
			var failure error
			if tc.branchFails {
				failure = errors.New("branch unavailable")
				g.branchErrors = map[string]error{q: failure}
			}
			links := []Link{{PaneID: "current", Path: "/current"}}
			a, now := cacheFixture(t, g, Checkout{Branch: "topic", HeadRepository: "fork/r", Repositories: []string{"up/r"}, Links: links})
			// Existing v1 records have only SavedAt, no per-PR observation.
			var records []cacheRecord
			if tc.cacheMine {
				records = append(records, cacheRecord{Key: "mine", SavedAt: now.Add(-tc.mineAge), PRs: []PullRequest{mine}})
			}
			if tc.cacheBranch {
				records = append(records, cacheRecord{Key: "branch:" + q, SavedAt: now.Add(-tc.branchAge), PRs: []PullRequest{branch}})
			}
			seedCache(t, a, g, records...)
			if tc.advanceMine {
				g.mineHook = func(context.Context) ([]PullRequest, error) {
					*now = now.Add(time.Second)
					return []PullRequest{mine}, nil
				}
			}
			// Reopening must preserve precedence without any in-memory metadata.
			updates := cacheLoadResult(t, reopenCache(a), false, failure)
			last := updates[len(updates)-1]
			want := branch
			if tc.wantMine {
				want = mine
			}
			want.Links = links
			if !reflect.DeepEqual(last.Catalog.PRs, []PullRequest{want}) || last.Cached != tc.branchFails {
				t.Fatalf("last = %+v; want PR %+v, stale %v", last, want, tc.branchFails)
			}
			if calls, _ := g.counts(); calls != tc.mineCalls || g.calls[q] != tc.branchCalls {
				t.Fatal("unexpected requests", calls, g.calls)
			}
			if !tc.branchFails {
				// Live observation times must survive another popup, too.
				again := cacheLoad(t, reopenCache(a), false)
				if len(again) < 2 {
					t.Fatal("reopen missing local or authoritative publication", again)
				}
				first, last := again[0], again[len(again)-1]
				if len(first.Catalog.PRs) != 1 || !first.Catalog.PRs[0].IsLocal() || last.Cached || !reflect.DeepEqual(last.Catalog.PRs, []PullRequest{want}) {
					t.Fatal("reopen lost newest snapshot", again)
				}
				if calls, _ := g.counts(); calls != tc.mineCalls || g.calls[q] != tc.branchCalls {
					t.Fatal("reopen fetched fresh sources", calls, g.calls)
				}
			}
		})
	}
}
