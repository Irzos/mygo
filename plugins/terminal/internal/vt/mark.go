package vt

import "unsafe"

const dataCursorPendingWrap = 5

// Mark tracks a boundary on the primary screen. No untracked GridRef
// survives a write or a resize.
type Mark struct {
	cell, neighbor uintptr
	after          bool
}

// A boundary counts columns before the next character. x can be the
// width of the screen when the last column has a pending wrap.
type boundary struct{ x, y int }

func (t *Terminal) screenCell(x, y int) (GridRef, bool) {
	r := GridRef{size: unsafe.Sizeof(GridRef{})}
	p := point{tag: pointScreen, x: uint16(x), y: uint32(y)}
	found := terminalGridRef(t.h, p, &r) == 0
	return r, found
}

func (t *Terminal) cursorBoundary() (boundary, bool) {
	x, y := t.Cursor()
	y += t.ScrollbackRows()
	var pending bool
	if t.get(dataCursorPendingWrap, unsafe.Pointer(&pending)) != nil {
		return boundary{}, false
	}
	if pending {
		x++
	} else if x > 0 {
		// Moving the cursor onto the second cell of a wide character
		// leaves the whole character to its right.
		r, found := t.screenCell(x, y)
		var raw uint64
		if !found || !ok(call(fnGridRefCell, uintptr(unsafe.Pointer(&r)), uintptr(unsafe.Pointer(&raw)))) {
			return boundary{}, false
		}
		if Wide(cell.wide.of(raw)) == SpacerTail {
			x--
		}
	}
	return boundary{x, y}, true
}

func (t *Terminal) wrapsFromAbove(y int) bool {
	if y == 0 {
		return false
	}
	prev, found := t.screenCell(0, y-1)
	if !found {
		return false
	}
	_, wrap := rowOf(&prev)
	return wrap
}

// Mark tracks the cursor, or the beginning of its soft-wrapped line.
func (t *Terminal) Mark(lineStart bool) *Mark {
	cols, _ := t.Size()
	if cols < 2 || t.AltScreen() {
		return nil
	}
	b, found := t.cursorBoundary()
	if !found {
		return nil
	}
	if lineStart {
		b.x = 0
		for t.wrapsFromAbove(b.y) {
			b.y--
		}
	}

	// Follow the last cell before the boundary when there is one.
	// On narrowing, Ghostty can trim the blank cell after the text.
	m := &Mark{after: b.x > 0}
	if m.after {
		b.x--
	}
	p := point{tag: pointScreen, x: uint16(b.x), y: uint32(b.y)}
	if terminalGridRefTrack(t.h, p, &m.cell) != 0 {
		return nil
	}
	// Pruning invalidates a tracked ref, but ED 3 moves every ref in
	// the erased rows to the same cell. Track a second position on
	// this line to detect that collapse without parsing the VT stream.
	// Prefer an earlier cell: a blank after the text can collapse onto
	// the last character when the line reflows to exactly fill a row.
	switch {
	case p.x > 0:
		p.x--
	case !lineStart && t.wrapsFromAbove(b.y):
		p.y--
	default:
		p.x++
	}
	if terminalGridRefTrack(t.h, p, &m.neighbor) != 0 {
		m.Free()
		return nil
	}
	return m
}

// Free releases the two tracked grid references.
func (m *Mark) Free() {
	call(fnTrackedGridRefFree, m.cell)
	call(fnTrackedGridRefFree, m.neighbor)
	m.cell, m.neighbor = 0, 0
}

func (t *Terminal) resolve(m *Mark) (boundary, bool) {
	var a, b GridRef
	a.size, b.size = unsafe.Sizeof(a), unsafe.Sizeof(b)
	if !ok(call(fnTrackedGridRefSnapshot, m.cell, uintptr(unsafe.Pointer(&a)))) ||
		!ok(call(fnTrackedGridRefSnapshot, m.neighbor, uintptr(unsafe.Pointer(&b)))) || a == b {
		return boundary{}, false
	}
	x, y, found := t.pointOf(&a, pointScreen)
	if m.after {
		x++
	}
	return boundary{x, y}, found
}

// TextBetween formats a half-open range. A nil end reads up to the
// cursor without allocating a tracked reference for each read.
func (t *Terminal) TextBetween(start, end *Mark) (string, bool) {
	if t.AltScreen() {
		return "", false
	}
	a, found := t.resolve(start)
	if !found {
		return "", false
	}
	var b boundary
	if end == nil {
		b, found = t.cursorBoundary()
	} else {
		b, found = t.resolve(end)
	}
	if !found || b.y < a.y || b.y == a.y && b.x < a.x {
		return "", false
	}
	if a == b {
		return "", true
	}

	// Ghostty selections include both endpoints. Step across the row
	// boundary on either side without picking up a cell on the next row.
	cols, _ := t.Size()
	if a.x == cols {
		a.x, a.y = 0, a.y+1
	}
	if b.x == 0 {
		b.x, b.y = cols, b.y-1
	}
	if a.y > b.y {
		return "", true
	}
	var s Selection
	s.size = unsafe.Sizeof(s)
	if s.start, found = t.screenCell(a.x, a.y); !found {
		return "", false
	}
	if s.end, found = t.screenCell(b.x-1, b.y); !found {
		return "", false
	}
	return t.selectionText(&s)
}
