package terminal

import "github.com/egoist/mygo/plugins/terminal/internal/vt"

// TextMark follows a position on a terminal's primary screen as output
// scrolls and lines wrap again on resize. It keeps no copy of the text:
// writing over a cell changes what a later read sees. Close the mark
// when done. Copies share the same mark. The zero value marks nothing.
type TextMark struct {
	t    *Terminal
	mark *vt.Mark
}

// MarkCursor marks where the next character would be written, just
// past the last column if a wrap is pending. It returns the zero mark
// on the alternate screen, on a one-column screen, after Close or if
// the position could not be tracked.
func (t *Terminal) MarkCursor() TextMark { return t.mark(false) }

// MarkLineStart is like MarkCursor but marks the start of the cursor's
// line, following soft wraps back into the scrollback if needed.
func (t *Terminal) MarkLineStart() TextMark { return t.mark(true) }

func (t *Terminal) mark(lineStart bool) TextMark {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.term == nil {
		return TextMark{}
	}
	defer t.afterScrollbackRead()
	m := t.term.Mark(lineStart)
	if m == nil {
		return TextMark{}
	}
	if t.marks == nil {
		t.marks = make(map[*vt.Mark]struct{})
	}
	t.marks[m] = struct{}{}
	return TextMark{t, m}
}

// Close stops tracking the position. It is safe to call more than once.
func (m TextMark) Close() {
	t := m.t
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.marks[m.mark]; ok {
		delete(t.marks, m.mark)
		m.mark.Free()
	}
}

// closeMarks releases the emulator's marks before clearing the screen,
// replacing the emulator or closing it. The caller holds t.mu.
func (t *Terminal) closeMarks() {
	for m := range t.marks {
		m.Free()
	}
	t.marks = nil
}

// TextBetween reads from start up to but excluding end, joining soft
// wraps and trimming trailing blanks as Text does. It leaves the viewport
// and selection alone. An empty range returns "", true.
//
// It returns false for marks out of order, closed, lost or from another
// terminal, and while the alternate screen shows. A mark can be lost
// when its row is discarded, the screen is cleared or reset, or
// PrependHistory rebuilds the terminal.
func (t *Terminal) TextBetween(start, end TextMark) (string, bool) {
	if end.t != t {
		return "", false
	}
	return t.textBetween(start, end.mark)
}

// TextToCursor is like TextBetween with the current cursor as the end,
// read together with the text under the terminal's lock.
func (t *Terminal) TextToCursor(start TextMark) (string, bool) {
	return t.textBetween(start, nil)
}

func (t *Terminal) textBetween(start TextMark, end *vt.Mark) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.term == nil || start.t != t {
		return "", false
	}
	if _, ok := t.marks[start.mark]; !ok {
		return "", false
	}
	if end != nil {
		if _, ok := t.marks[end]; !ok {
			return "", false
		}
	}
	defer t.afterScrollbackRead()
	return t.term.TextBetween(start.mark, end)
}
