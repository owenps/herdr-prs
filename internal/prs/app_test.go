package prs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// All access during concurrent branch lookups is protected. No CLI or API calls.
type catalogGitHub struct {
	mu           sync.Mutex
	mine         []PullRequest
	mineErr      error
	branches     map[string][]PullRequest
	branchErrors map[string]error
	warnings     []string
	calls        map[string]int
	branch       func(context.Context, string, string) ([]PullRequest, error)
}

func (g *catalogGitHub) Mine(ctx context.Context) ([]PullRequest, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return append([]PullRequest(nil), g.mine...), g.mineErr
}
func (g *catalogGitHub) ForBranch(ctx context.Context, repo, branch string) ([]PullRequest, error) {
	g.mu.Lock()
	key := (branchQuery{repo, branch}).key()
	if g.calls == nil {
		g.calls = map[string]int{}
	}
	g.calls[key]++
	prs, err, hook := append([]PullRequest(nil), g.branches[key]...), g.branchErrors[key], g.branch
	g.mu.Unlock()
	if hook != nil {
		return hook(ctx, repo, branch)
	}
	return prs, err
}
func (g *catalogGitHub) Detail(_ context.Context, p PullRequest) (Detail, error) {
	return Detail{PR: p, Body: "offline detail"}, nil
}
func (g *catalogGitHub) Warnings() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.warnings...)
}

type catalogSession struct {
	snapshot Snapshot
	err      error
}

func (s catalogSession) Snapshot(context.Context) (Snapshot, error) { return s.snapshot, s.err }
func catalogApp(g *catalogGitHub, checkouts ...Checkout) *App {
	return &App{Herdr: catalogSession{}, GitHubFactory: func() GitHub { return g }, Discover: func(context.Context, Snapshot, string, string, string) ([]Checkout, []string, error) {
		return checkouts, nil, nil
	}}
}
func catalogPR(repo string, number int, head, branch, state string) PullRequest {
	return PullRequest{Repository: repo, Number: number, HeadRepository: head, Branch: branch, State: state}
}
func catalogKeys(c Catalog) []string {
	keys := make([]string, 0, len(c.PRs))
	for _, p := range c.PRs {
		keys = append(keys, p.Key())
	}
	sort.Strings(keys)
	return keys
}
func catalogWarning(warnings []string, text string) bool {
	for _, w := range warnings {
		if strings.Contains(w, text) {
			return true
		}
	}
	return false
}

func TestAppCatalogDeduplicatesIdentityAndRebuildsLinks(t *testing.T) {
	link := Link{WorkspaceID: "ws", PaneID: "pane", Path: "/offline", LocalBranch: "local"}
	matching := catalogPR("upstream/repo", 7, "FORK/Repo", "Topic", "OPEN")
	duplicate := matching
	duplicate.Repository = "UPSTREAM/REPO"
	otherRepo := matching
	otherRepo.Repository = "other/repo" // Same number in another base repository is distinct.
	unlinked := catalogPR("mine/repo", 1, "mine/repo", "elsewhere", "UNKNOWN")
	unlinked.Links = []Link{{PaneID: "stale"}}
	g := &catalogGitHub{mine: []PullRequest{unlinked, matching, duplicate, otherRepo}, branches: map[string][]PullRequest{
		(branchQuery{"upstream/repo", "Topic"}).key(): {matching, duplicate},
	}}
	c, err := catalogApp(g, Checkout{Branch: "Topic", HeadRepository: "fork/repo", Repositories: []string{"upstream/repo", "UPSTREAM/REPO"}, Links: []Link{link, link}}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"mine/repo#1", "other/repo#7", "upstream/repo#7"}; !reflect.DeepEqual(catalogKeys(c), want) {
		t.Fatalf("keys = %v, want %v", catalogKeys(c), want)
	}
	for _, p := range c.PRs {
		if p.Key() == unlinked.Key() {
			if len(p.Links) != 0 {
				t.Errorf("stale authored links retained: %+v", p.Links)
			}
		} else if !reflect.DeepEqual(p.Links, []Link{link}) {
			t.Errorf("%s links = %+v", p.Key(), p.Links)
		}
	}
	if len(g.calls) != 1 || g.calls[(branchQuery{"upstream/repo", "Topic"}).key()] != 1 {
		t.Fatal("branch queries not deduplicated", g.calls)
	}
	if unlinked.Links[0].PaneID != "stale" {
		t.Fatal("Mine input mutated")
	}
}

func TestAppCatalogHeadIdentityAndAuthoredRetention(t *testing.T) {
	checkout, _ := catalogDefaultAndFeature("main")
	for _, state := range []string{"OPEN", "UNKNOWN", ""} {
		for _, authored := range []bool{false, true} {
			t.Run(fmt.Sprintf("state=%q/authored=%v", state, authored), func(t *testing.T) {
				var source []PullRequest
				want := map[string]PullRequest{}
				for _, identity := range []struct {
					head, branch string
					matches      bool
				}{
					{"FORK/R", "main", true}, {"other/r", "main", false}, {"fork/r", "Main", false}, {"", "main", false},
				} {
					p := catalogPR("up/r", len(source)+1, identity.head, identity.branch, state)
					p.Title = "PR title"
					p.URL = fmt.Sprintf("https://github.com/up/r/pull/%d", p.Number)
					p.Links = []Link{{PaneID: "stale"}}
					source = append(source, p)
					if authored || state == "OPEN" && identity.matches {
						p.Links = nil
						if identity.matches {
							p.Links = checkout.Links
						}
						want[p.Key()] = p
					}
				}
				// All four distinct PRs share a query but are retained and linked independently.
				g := &catalogGitHub{branches: map[string][]PullRequest{(branchQuery{"up/r", "main"}).key(): source}}
				if authored {
					g.mine = source
				}
				got, err := catalogApp(g, checkout).Load(context.Background())
				if err != nil || len(got.PRs) != len(want) {
					t.Fatalf("PR retention: got %+v, %v; want %+v", got.PRs, err, want)
				}
				for _, p := range got.PRs {
					if expected := want[p.Key()]; !reflect.DeepEqual(p, expected) || p.Group() != GroupInReview {
						t.Errorf("PR identity, lifecycle or links: got %+v; want %+v", p, expected)
					}
					delete(want, p.Key())
				}
				for _, p := range source {
					if !reflect.DeepEqual(p.Links, []Link{{PaneID: "stale"}}) {
						t.Errorf("source mutated: %+v", p)
					}
				}
			})
		}
	}
}

func TestAppCompletionSelectionGlobalAcrossQueriesAndCheckouts(t *testing.T) {
	old := catalogPR("a/repo", 1, "fork/repo", "topic", "MERGED")
	old.CompletedAt, old.UpdatedAt = "2025-01-01T00:00:00Z", "2026-01-01T00:00:00Z"
	latest := catalogPR("b/repo", 2, "fork/repo", "topic", "CLOSED")
	latest.CompletedAt = "2025-03-01T00:00:00Z"
	fallback := catalogPR("b/repo", 3, "fork/repo", "topic", "MERGED")
	fallback.UpdatedAt = "2025-02-01T00:00:00Z"
	completed := []PullRequest{old, latest, fallback}
	tied := latest
	tied.CompletedAt = old.CompletedAt
	withOpen := []PullRequest{tied, old, catalogPR("a/repo", 3, "fork/repo", "topic", "OPEN"), catalogPR("b/repo", 4, "fork/repo", "topic", "OPEN")}

	first := Checkout{Path: "/first", Branch: "topic", HeadRepository: "fork/repo", Repositories: []string{"a/repo"}, Links: []Link{{PaneID: "first"}}}
	second, both, reversed := first, first, first
	second.Path, second.Repositories, second.Links = "/second", []string{"b/repo"}, []Link{{PaneID: "second"}}
	both.Repositories, reversed.Repositories = []string{"a/repo", "b/repo"}, []string{"b/repo", "a/repo"}
	for _, tc := range []struct {
		name      string
		checkouts []Checkout
		prs       []PullRequest
		want      []string
	}{
		{"multiple queries", []Checkout{both}, completed, []string{"b/repo#2"}},
		{"reversed queries", []Checkout{reversed}, completed, []string{"b/repo#2"}},
		{"multiple checkouts", []Checkout{first, second}, completed, []string{"b/repo#2"}},
		{"reversed checkouts", []Checkout{second, first}, completed, []string{"b/repo#2"}},
		{"completion tie", []Checkout{reversed}, []PullRequest{tied, old}, []string{"a/repo#1"}},
		{"all open beat completed", []Checkout{reversed}, withOpen, []string{"a/repo#3", "b/repo#4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &catalogGitHub{branches: map[string][]PullRequest{}}
			for _, p := range tc.prs {
				key := (branchQuery{p.Repository, p.Branch}).key()
				g.branches[key] = append(g.branches[key], p)
			}
			c, err := catalogApp(g, tc.checkouts...).Load(context.Background())
			if err != nil || !reflect.DeepEqual(catalogKeys(c), tc.want) {
				t.Fatalf("got %v, %v; want %v", catalogKeys(c), err, tc.want)
			}
			for _, p := range c.PRs {
				if len(p.Links) != len(tc.checkouts) {
					t.Fatalf("%s links = %+v", p.Key(), p.Links)
				}
			}
		})
	}
}

func TestAppDeduplicatedQueriesUseFourConcurrentWorkers(t *testing.T) {
	started := make(chan string, 8)
	release := make(chan struct{})
	g := &catalogGitHub{branch: func(ctx context.Context, repo, branch string) ([]PullRequest, error) {
		started <- repo + "/" + branch
		select {
		case <-release:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	checkouts := []Checkout{{Path: "/first", Branch: "topic", HeadRepository: "fork/r", Repositories: []string{"a/r", "b/r", "c/r", "d/r", "e/r", "A/R"}}, {Path: "/second", Branch: "topic", HeadRepository: "fork/r", Repositories: []string{"a/r"}}, {Path: "/third", Branch: "Topic", HeadRepository: "fork/r", Repositories: []string{"a/r"}}}
	done := make(chan struct{})
	var loadErr error
	go func() { _, loadErr = catalogApp(g, checkouts...).Load(ctx); close(done) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("Load did not stop")
		}
	}()
	for i := 0; i < 4; i++ {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("four branch workers did not start")
		}
	}
	select {
	case extra := <-started:
		t.Fatalf("more than four concurrent lookups: %s", extra)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
		if loadErr != nil {
			t.Fatal(loadErr)
		}
	case <-ctx.Done():
		t.Fatal("Load blocked")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.calls) != 6 {
		t.Fatalf("queries = %v; want six distinct repo/branch identities", g.calls)
	}
	for q, count := range g.calls {
		if count != 1 {
			t.Errorf("%q called %d times", q, count)
		}
	}
}

func TestAppWarningsAndErrors(t *testing.T) {
	mine := catalogPR("mine/repo", 1, "", "topic", "OPEN")
	g := &catalogGitHub{mine: []PullRequest{mine}, warnings: []string{"partial checks", "partial checks"}}
	a := catalogApp(g)
	a.Herdr = catalogSession{err: errors.New("offline socket")}
	a.Discover = func(context.Context, Snapshot, string, string, string) ([]Checkout, []string, error) {
		t.Error("discovery after snapshot failure")
		return nil, nil, nil
	}
	c, err := a.Load(context.Background())
	if err != nil || len(c.PRs) != 1 || len(c.Warnings) != 2 || !catalogWarning(c.Warnings, "Herdr linkage unavailable: offline socket") || !catalogWarning(c.Warnings, "partial checks") {
		t.Fatalf("snapshot warning: %+v, %v", c, err)
	}
	g.branchErrors = map[string]error{(branchQuery{"a/repo", "topic"}).key(): errors.New("lookup failed")}
	a = catalogApp(g)
	a.Discover = func(context.Context, Snapshot, string, string, string) ([]Checkout, []string, error) {
		return []Checkout{{Path: "/local", Branch: "topic", HeadRepository: "fork/repo", Repositories: []string{"a/repo"}}}, []string{"ambiguous checkout", "ambiguous checkout"}, nil
	}
	c, err = a.Load(context.Background())
	if err != nil || !reflect.DeepEqual(catalogKeys(c), []string{"local:/local", "mine/repo#1"}) || len(c.Warnings) != 3 || !catalogWarning(c.Warnings, "a/repo (topic): lookup failed") || !catalogWarning(c.Warnings, "ambiguous checkout") {
		t.Fatalf("branch/discovery warnings: %+v, %v", c, err)
	}
	failure := errors.New("mine unavailable")
	g.mineErr = failure
	if _, err := a.Load(context.Background()); !errors.Is(err, failure) {
		t.Fatalf("Mine error = %v", err)
	}
	g.mineErr = nil
	a.Discover = func(context.Context, Snapshot, string, string, string) ([]Checkout, []string, error) {
		return nil, nil, failure
	}
	if _, err := a.Load(context.Background()); !errors.Is(err, failure) {
		t.Fatalf("discovery error = %v", err)
	}
	if d, err := a.Detail(context.Background(), mine); err != nil || d.PR.Key() != mine.Key() || d.Body != "offline detail" {
		t.Fatalf("detail delegation = %+v, %v", d, err)
	}
}

func TestAppCancellation(t *testing.T) {
	for _, where := range []string{"before discovery", "snapshot", "discovery", "branch"} {
		t.Run(where, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			g := &catalogGitHub{}
			a := catalogApp(g, Checkout{Path: "/local", Branch: "topic", HeadRepository: "fork/repo", Repositories: []string{"a/repo", "b/repo", "c/repo", "d/repo", "e/repo"}})
			switch where {
			case "before discovery":
				cancel()
			case "snapshot":
				a.Herdr = catalogCancelSession{cancel: cancel}
			case "discovery":
				a.Discover = func(context.Context, Snapshot, string, string, string) ([]Checkout, []string, error) {
					cancel()
					return nil, nil, context.Canceled
				}
			case "branch":
				g.branch = func(ctx context.Context, _, _ string) ([]PullRequest, error) {
					cancel()
					<-ctx.Done()
					return nil, ctx.Err()
				}
			}
			if _, err := a.Load(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation = %v", err)
			}
		})
	}
}

type catalogCancelSession struct{ cancel context.CancelFunc }

func (s catalogCancelSession) Snapshot(context.Context) (Snapshot, error) {
	s.cancel()
	return Snapshot{}, context.Canceled
}

func catalogUnsetEnv(t *testing.T, key string) {
	t.Helper()
	value, existed := os.LookupEnv(key)
	t.Cleanup(func() {
		if existed {
			_ = os.Setenv(key, value)
		} else {
			_ = os.Unsetenv(key)
		}
	})
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
}
func TestNewAppOriginAndPopupEnvironment(t *testing.T) {
	for _, opened := range []bool{false, true} {
		t.Run(fmt.Sprint(opened), func(t *testing.T) {
			t.Setenv("HERDR_PANE_ID", "popup")
			t.Setenv("HERDR_WORKSPACE_ID", "popup-workspace")
			t.Setenv("HERDR_PRS_ORIGIN_WORKSPACE", "origin-workspace")
			if opened {
				t.Setenv("HERDR_PRS_ORIGIN_PANE", "origin")
			} else {
				catalogUnsetEnv(t, "HERDR_PRS_ORIGIN_PANE")
			}
			a := NewApp(&Herdr{})
			wantPane, wantWorkspace, wantPopup := "popup", "popup-workspace", ""
			if opened {
				wantPane, wantWorkspace, wantPopup = "origin", "origin-workspace", "popup"
			}
			if a.OriginPane != wantPane || a.OriginWorkspace != wantWorkspace || a.PopupPane != wantPopup {
				t.Fatalf("origins = %q %q %q", a.OriginPane, a.OriginWorkspace, a.PopupPane)
			}
		})
	}
	t.Run("empty captured pane remains intentional", func(t *testing.T) {
		t.Setenv("HERDR_PANE_ID", "popup")
		t.Setenv("HERDR_PRS_ORIGIN_PANE", "")
		t.Setenv("HERDR_PRS_ORIGIN_WORKSPACE", "origin-workspace")
		a := NewApp(&Herdr{})
		if a.OriginPane != "" || a.OriginWorkspace != "origin-workspace" || a.PopupPane != "popup" {
			t.Fatalf("empty captured origin ignored: %+v", a)
		}
	})
	t.Run("actual discovery excludes popup", func(t *testing.T) {
		root := herdrOriginRepo(t, "fork/repo")
		t.Setenv("HERDR_PANE_ID", "popup")
		t.Setenv("HERDR_PRS_ORIGIN_PANE", "origin")
		t.Setenv("HERDR_PRS_ORIGIN_WORKSPACE", "ws")
		a := NewApp(&Herdr{})
		a.Herdr = catalogSession{snapshot: Snapshot{Panes: []Pane{{ID: "popup", WorkspaceID: "ws", CWD: root}, {ID: "origin", WorkspaceID: "ws", CWD: root}}}}
		g := &catalogGitHub{branches: map[string][]PullRequest{(branchQuery{"fork/repo", "local"}).key(): {catalogPR("fork/repo", 1, "fork/repo", "local", "OPEN")}}}
		a.GitHubFactory = func() GitHub { return g }
		c, err := a.Load(context.Background())
		if err != nil || len(c.PRs) != 1 || len(c.PRs[0].Links) != 1 || c.PRs[0].Links[0].PaneID != "origin" || !c.PRs[0].Links[0].Current {
			t.Fatalf("popup/origin linkage = %+v, %v", c, err)
		}
	})
}
