package ui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
	"github.com/owenps/herdr-prs/internal/prs"
)

// Controlled provider stages; requests and rendering still use returned commands.
func framePreview(t *testing.T) (*streamHarness, prs.Detail, chan prs.DetailUpdate, chan prs.CatalogUpdate) {
	t.Helper()
	useColorProfile(t, termenv.TrueColor)
	d := styledDetail()
	details, catalogs := make(chan prs.DetailUpdate, 1), make(chan prs.CatalogUpdate, 1)
	details <- prs.DetailUpdate{Detail: d, Cached: true}
	h := newStreamHarness(t, Actions{
		LoadStream: func(ctx context.Context, force bool, emit func(prs.CatalogUpdate)) error {
			if !force {
				emit(prs.CatalogUpdate{Catalog: prs.Catalog{PRs: []prs.PullRequest{d.PR, fixture(2)}}, Cached: true})
			}
			return relayUpdates(ctx, catalogs, emit)
		},
		DetailStream: func(ctx context.Context, _ prs.PullRequest, _ bool, emit func(prs.DetailUpdate)) error {
			return relayUpdates(ctx, details, emit)
		},
	})
	h.m.markdownProfile = termenv.TrueColor
	h.start(h.m.Init())
	h.until(t, func() bool { return h.m.detail != nil })
	if len(h.m.renderPending) != 1 || strings.Contains(plainDetail(h.m), "Old styled heading") {
		t.Fatal("first body published before render delivery")
	}
	h.until(t, func() bool { return len(h.m.renderPending) == 0 })
	assertMDColor(t, strings.Join(h.m.detailLines(), "\n"), "Old styled heading", mdGold)
	return h, d, details, catalogs
}

// Hold a genuine completed render while newer input invalidates it.
func nextRenderedFrame(t *testing.T, h *streamHarness) renderedDetailMsg {
	t.Helper()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case msg := <-h.messages:
			if frame, ok := msg.(renderedDetailMsg); ok {
				return frame
			}
			h.deliver(msg)
		case <-timer.C:
			t.Fatal("render command did not return")
		}
	}
}

func plainDetail(m *Model) string { return ansi.Strip(strings.Join(m.detailLines(), "\n")) }

func scrolledPreviewFrame(m *Model, lines int) []string {
	press(m, tea.KeyTab)
	for range lines {
		press(m, tea.KeyDown)
	}
	return slices.Clone(m.detailLines())
}

func TestIdenticalCachedLiveAndCatalogStagesReuseRenderedProse(t *testing.T) {
	h, d, details, catalogs := framePreview(t)
	m := h.m
	frame, epoch := scrolledPreviewFrame(m, 5), m.renderEpoch
	details <- prs.DetailUpdate{Detail: d}
	h.until(t, func() bool { return !m.detailStale })
	catalogs <- prs.CatalogUpdate{Catalog: cloneCatalog(m.catalog)}
	h.until(t, func() bool { return !m.stale })
	if m.renderEpoch != epoch || !slices.Equal(frame, m.detailLines()) || m.detailTop != 5 {
		t.Fatal("identical provider stages reparsed/flickered/scrolled")
	}
	fresh := cloneCatalog(m.catalog)
	fresh.PRs[0].MergeState = "CLEAN"
	catalogs <- prs.CatalogUpdate{Catalog: fresh}
	h.until(t, func() bool { return m.detail.PR.Status() == "ready" })
	if m.renderEpoch != epoch || !strings.Contains(plainDetail(m), "ready") || !strings.Contains(plainDetail(m), "Old styled heading") {
		t.Fatalf("header-only status update: epoch=%d want=%d detail=%s", m.renderEpoch, epoch, plainDetail(m))
	}
	details <- prs.DetailUpdate{Detail: d, Cached: true}
	h.until(t, func() bool { return m.detailStale })
	if m.renderEpoch != epoch || m.detail.PR.Status() != "ready" || m.detailTop != 5 {
		t.Fatal("old cached prose regressed newer metadata or scroll")
	}
	// Navigation rebinds cached prose to current catalog metadata, without I/O.
	press(m, tea.KeyTab)
	press(m, tea.KeyDown)
	if cmd := press(m, tea.KeyUp); cmd != nil || m.detail.PR.Status() != "ready" || !strings.Contains(plain(m), "Old styled heading") {
		t.Fatal("selection cache lost authoritative status/rendered prose")
	}
}

func TestSamePRProseSwapsAtomicallyWithoutScrollLoss(t *testing.T) {
	h, d, details, _ := framePreview(t)
	m := h.m
	frame := scrolledPreviewFrame(m, 7)
	changed := d
	changed.Body = "# New styled heading\n\n" + strings.Repeat("new paragraph\n\n", 25)
	details <- prs.DetailUpdate{Detail: changed}
	h.until(t, func() bool { return m.detail.Body == changed.Body })
	if !slices.Equal(frame, m.detailLines()) || m.detailTop != 7 || strings.Contains(plainDetail(m), "New styled heading") {
		t.Fatal("pending same-PR prose lost complete styled frame/scroll")
	}
	h.until(t, func() bool { return len(m.renderPending) == 0 })
	assertMDColor(t, strings.Join(m.detailLines(), "\n"), "New styled heading", mdGold)
	if strings.Contains(plainDetail(m), "Old styled heading") || m.detailTop != 7 {
		t.Fatal("atomic replacement failed")
	}
}

func TestExplicitRefreshRejectsCompletedOldRenderAndReusesIdenticalFrame(t *testing.T) {
	h, d, details, _ := framePreview(t)
	m := h.m
	frame := scrolledPreviewFrame(m, 7)
	obsolete := d
	obsolete.Body = "# Obsolete refresh body"
	details <- prs.DetailUpdate{Detail: obsolete}
	h.until(t, func() bool { return m.detail.Body == obsolete.Body })
	late := nextRenderedFrame(t, h)
	if !slices.Equal(frame, m.detailLines()) {
		t.Fatal("render command mutated model before delivery")
	}
	h.deliver(tea.KeyMsg{Type: tea.KeyCtrlR})
	h.deliver(late)
	if !slices.Equal(frame, m.detailLines()) || m.detailTop != 7 || strings.Contains(plainDetail(m), "Obsolete refresh body") {
		t.Fatal("late render replaced retained refresh frame")
	}
	epoch := m.renderEpoch
	h.until(t, func() bool { return m.detailLoading && !m.detailDebouncing })
	details <- prs.DetailUpdate{Detail: d}
	h.until(t, func() bool { return m.detail.Body == d.Body })
	if m.renderEpoch != epoch || !slices.Equal(frame, m.detailLines()) || m.detailTop != 7 {
		t.Fatal("identical forced response reparsed/scrolled complete front buffer")
	}
}

func TestPreviewFrameRejectsCompletedRenderAfterInvalidation(t *testing.T) {
	for _, reason := range []string{"content", "selection", "resize", "quit"} {
		t.Run(reason, func(t *testing.T) {
			h, pending, details, _ := framePreview(t)
			m := h.m
			pending.Body = "# Pending body"
			details <- prs.DetailUpdate{Detail: pending}
			h.until(t, func() bool { return m.detail.Body == pending.Body })
			late := nextRenderedFrame(t, h)
			switch reason {
			case "content":
				pending.Body = "# Current body"
				details <- prs.DetailUpdate{Detail: pending}
				h.until(t, func() bool { return m.detail.Body == pending.Body })
			case "selection":
				h.deliver(tea.KeyMsg{Type: tea.KeyDown})
			case "resize":
				h.deliver(tea.WindowSizeMsg{Width: 150, Height: 24})
			case "quit":
				h.deliver(tea.KeyMsg{Type: tea.KeyEsc})
			}
			h.deliver(late)
			if strings.Contains(plain(m), "Pending body") {
				t.Fatal("invalidated completed render published")
			}
			switch reason {
			case "content":
				h.until(t, func() bool { return len(m.renderPending) == 0 })
				assertMDColor(t, strings.Join(m.detailLines(), "\n"), "Current body", mdGold)
			case "selection":
				if m.detail != nil || m.detailTop != 0 || strings.Contains(plain(m), "Old styled heading") {
					t.Fatal("selection retained another item's frame")
				}
				h.deliver(tea.KeyMsg{Type: tea.KeyUp})
				h.until(t, func() bool { return m.detail != nil && len(m.renderPending) == 0 })
				assertMDColor(t, strings.Join(m.detailLines(), "\n"), "Pending body", mdGold)
			case "resize":
				if strings.Contains(plainDetail(m), "Old styled heading") || !strings.Contains(m.notices(), "Loading") {
					t.Fatal("resize reused old-width frame or hid render progress")
				}
				h.until(t, func() bool { return len(m.renderPending) == 0 })
				assertMDColor(t, strings.Join(m.detailLines(), "\n"), "Pending body", mdGold)
				assertDimensions(t, m)
			case "quit":
				if !m.quitting || strings.Contains(plainDetail(m), "Pending body") {
					t.Fatal("quit accepted completed rendering")
				}
			}
		})
	}
}
