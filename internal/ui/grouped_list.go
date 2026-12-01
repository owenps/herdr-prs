package ui

import "github.com/owenps/herdr-prs/internal/prs"

// The list keeps item coordinates (cursor/top); this private layout owns the
// translation to terminal lines, including a context heading at any viewport top.
// Rows must already be grouped. Counts always describe the entire filtered group.
type groupedListLayout struct {
	groups []listGroup
	items  []int // group index by item
}

type listGroup struct {
	name  prs.Group
	count int
}

func groupedList(rows []prs.PullRequest) groupedListLayout {
	l := groupedListLayout{items: make([]int, len(rows))}
	for i, p := range rows {
		group := p.Group()
		if len(l.groups) == 0 || l.groups[len(l.groups)-1].name != group {
			l.groups = append(l.groups, listGroup{name: group})
		}
		last := len(l.groups) - 1
		l.groups[last].count++
		l.items[i] = last
	}
	return l
}

func (l groupedListLayout) group(item int) listGroup { return l.groups[l.items[item]] }

func (l groupedListLayout) startsGroup(item int) bool {
	return item == 0 || l.items[item] != l.items[item-1]
}

// One line per item and per group through the selected row, both inclusive.
func (l groupedListLayout) height(top, cursor int) int {
	return (cursor - top + 1) + (l.items[cursor] - l.items[top] + 1)
}

func (l groupedListLayout) keepVisible(top, cursor, height int) int {
	if len(l.items) == 0 {
		return 0
	}
	top = min(max(0, top), cursor)
	if height < 2 {
		// Selection beats headings on one-line terminals.
		return cursor
	}
	for top < cursor && l.height(top, cursor) > height {
		top++
	}
	// Backfill a short tail after expansion without disturbing a full viewport.
	for top > 0 && l.height(top-1, len(l.items)-1) <= height {
		top--
	}
	return top
}

// end is exclusive: do not show a heading unless its first row also fits.
func (l groupedListLayout) end(top, height int) int {
	if height == 1 {
		return min(top+1, len(l.items))
	}
	end := top
	for end < len(l.items) && l.height(top, end) <= height {
		end++
	}
	return end
}

func (l groupedListLayout) page(cursor, direction, height int) int {
	if len(l.items) == 0 || height < 2 {
		return cursor + direction
	}
	if direction > 0 {
		return l.end(cursor, height)
	}
	return l.keepVisible(0, cursor, height) - 1
}
