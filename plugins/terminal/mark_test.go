package terminal

import (
	"strings"
	"sync"
	"testing"
	"testing/synctest"
)

func markTerminal(t *testing.T, cols, rows int) *Terminal {
	t.Helper()
	loadLib(t)
	term, err := New(Options{Conn: newPipe()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { term.Close() })
	term.Resize(cols, rows)
	return term
}

func checkRange(t *testing.T, term *Terminal, start, end TextMark, want string) {
	t.Helper()
	if got, ok := term.TextBetween(start, end); !ok || got != want {
		t.Fatalf("TextBetween = %q, %v, want %q, true", got, ok, want)
	}
}

func checkToCursor(t *testing.T, term *Terminal, start TextMark, want string) {
	t.Helper()
	if got, ok := term.TextToCursor(start); !ok || got != want {
		t.Fatalf("TextToCursor = %q, %v, want %q, true", got, ok, want)
	}
}

func TestTextMarkReflow(t *testing.T) {
	term := markTerminal(t, 8, 2)
	// On the second paste only the first line has echoed. The prompt
	// already starts in scrollback, and an identical command precedes it.
	const prefix = "user$ echo start && "
	const paste = "cat <<EOF\r\nhello\r\nEOF"
	term.Feed([]byte(prefix + paste + "\r\nhello\r\n" + prefix))
	line, start := term.MarkLineStart(), term.MarkCursor()
	term.Feed([]byte("cat <<EOF\r\n"))
	checkToCursor(t, term, line, prefix+"cat <<EOF")
	checkToCursor(t, term, start, "cat <<EOF")
	term.Feed([]byte("hello\r\nEOF"))
	end := term.MarkCursor()
	term.Feed([]byte(strings.Repeat("\r\nnext", 20)))
	const want = "cat <<EOF\nhello\nEOF"
	for _, cols := range []int{8, 16, 6, 36} {
		term.Resize(cols, 3)
		checkRange(t, term, line, end, prefix+want)
		checkRange(t, term, start, end, want)
	}
}

// The final j starts a continuation row alone. When all ten letters
// fit exactly on one row, the blank after j no longer has its own cell.
func TestTextMarkExactWidth(t *testing.T) {
	term := markTerminal(t, 3, 6)
	start := term.MarkCursor()
	term.Feed([]byte("abcdefghij"))
	end := term.MarkCursor()
	for _, cols := range []int{4, 10, 3, 14} {
		term.Resize(cols, 6)
		checkRange(t, term, start, end, "abcdefghij")
	}
}

func TestTextMarkEdges(t *testing.T) {
	term := markTerminal(t, 5, 4)
	start := term.MarkCursor()
	term.Feed([]byte("abc中"))
	edge := term.MarkCursor() // pending wrap on the wide character
	checkToCursor(t, term, start, "abc中")
	checkToCursor(t, term, edge, "")
	term.Feed([]byte("Z"))
	end := term.MarkCursor()
	for _, cols := range []int{5, 8, 4, 10} {
		term.Resize(cols, 4)
		checkRange(t, term, start, edge, "abc中")
		checkRange(t, term, edge, end, "Z")
		checkRange(t, term, end, end, "")
	}
	if _, ok := term.TextBetween(end, start); ok {
		t.Fatal("read a reversed range")
	}

	term.Feed([]byte("\x1bcAe\u0301中Z\x1b[1;4H")) // cursor on the second half of 中
	line := term.MarkLineStart()
	middle := term.MarkCursor()
	checkToCursor(t, term, line, "Ae\u0301")
	term.Feed([]byte("\x1b[1;6H"))
	checkRange(t, term, line, middle, "Ae\u0301")
	checkToCursor(t, term, middle, "中Z")
}

func TestTextMarkOverwritten(t *testing.T) {
	term := markTerminal(t, 8, 3)
	term.Feed([]byte("old\r\nZZZ\r\n\x1b[H"))
	start := term.MarkCursor()
	term.Feed([]byte("now\r\n"))
	// Ghostty selections include their last cell. The cursor's Z must
	// not appear in either read, even with no pending wrap.
	checkToCursor(t, term, start, "now")
	checkRange(t, term, start, term.MarkCursor(), "now")
	term.Feed([]byte("\x1b[Hnew"))
	checkToCursor(t, term, start, "new")
}

func TestTextMarkSelection(t *testing.T) {
	term := markTerminal(t, 20, 3)
	term.Feed([]byte(strings.Repeat("older\r\n", 10)))
	start := term.MarkCursor()
	term.Feed([]byte("here"))
	term.ScrollToRow(0)
	term.mu.Lock()
	sel, ok := term.term.SelectAll()
	if ok {
		term.term.SetSelection(&sel)
	}
	term.mu.Unlock()
	before, view := term.Selection(), term.Viewport()
	if !before.Selected || view.AtBottom {
		t.Fatal("want a selection while scrolled up")
	}
	checkToCursor(t, term, start, "here")
	checkRange(t, term, term.MarkLineStart(), term.MarkCursor(), "here")
	if term.Selection() != before || term.Viewport() != view {
		t.Fatal("reading a range changed the selection or viewport")
	}
}

func TestTextMarkCompressed(t *testing.T) {
	loadLib(t)
	synctest.Test(t, func(t *testing.T) {
		term := markTerminal(t, 40, 4)
		start := term.MarkCursor()
		term.Feed([]byte("first"))
		end := term.MarkCursor()
		term.Feed([]byte(strings.Repeat("\r\nmore", 5000)))
		term.mu.Lock()
		for term.term.Compress() {
		}
		term.compression = &compression{}
		term.mu.Unlock()
		checkRange(t, term, start, end, "first")
		if _, timer, _, _ := compressionState(term); timer == nil {
			t.Fatal("reading the range did not schedule compression again")
		}
	})
}

func TestTextMarkLifetime(t *testing.T) {
	term := markTerminal(t, 20, 3)
	other := markTerminal(t, 20, 3)
	start, foreign := term.MarkCursor(), other.MarkCursor()
	term.Feed([]byte("primary"))
	end := term.MarkCursor()
	for _, invalid := range []TextMark{{}, foreign} {
		if _, ok := term.TextToCursor(invalid); ok {
			t.Fatal("accepted invalid start")
		}
		if _, ok := term.TextBetween(start, invalid); ok {
			t.Fatal("accepted invalid end")
		}
	}
	term.Feed([]byte("\x1b[?1049hother"))
	if _, ok := term.TextBetween(start, end); ok || term.MarkCursor() != (TextMark{}) {
		t.Fatal("used a mark on the alternate screen")
	}
	term.Feed([]byte("\x1b[?1049l"))
	checkRange(t, term, start, end, "primary")
	duplicate := end
	end.Close()
	duplicate.Close()
	if _, ok := term.TextBetween(start, duplicate); ok {
		t.Fatal("read a closed mark")
	}
	term.Close()
	term.mu.Lock()
	live := len(term.marks)
	term.mu.Unlock()
	if live != 0 {
		t.Fatalf("%d marks after Close", live)
	}
	start.Close()
	if _, ok := term.TextToCursor(start); ok || term.MarkLineStart() != (TextMark{}) {
		t.Fatal("used a mark after terminal close")
	}
}

func TestTextMarkDiscarded(t *testing.T) {
	for _, n := range []int{4, 500} {
		term := markTerminal(t, 24, 3)
		old := term.MarkCursor()
		term.Feed([]byte(strings.Repeat("abcd\r\n", n)))
		current := term.MarkCursor()
		term.Feed([]byte("keep"))
		if n == 4 {
			term.ClearScrollback()
		} else {
			term.Feed([]byte("\x1b[3"))
			term.Feed([]byte("J"))
		}
		if _, ok := term.TextToCursor(old); ok {
			t.Fatal("erased mark now reads the first remaining row")
		}
		checkToCursor(t, term, current, "keep")
		term.ClearScreen()
		if _, ok := term.TextToCursor(current); ok {
			t.Fatal("mark survived ClearScreen")
		}
	}

	term := markTerminal(t, 80, 3)
	term.mu.Lock()
	term.term.SetScrollback(4096)
	term.mu.Unlock()
	old := term.MarkCursor()
	term.Feed([]byte(strings.Repeat("test\r\n", 5000)))
	if _, ok := term.TextToCursor(old); ok {
		t.Fatal("read a pruned mark")
	}
	last := term.MarkCursor()
	term.Feed([]byte("\x1bc"))
	if _, ok := term.TextToCursor(last); ok {
		t.Fatal("mark survived reset")
	}
}

func TestTextMarkPrepend(t *testing.T) {
	term := markTerminal(t, 20, 3)
	term.Feed([]byte("prompt $ "))
	old := term.MarkLineStart()
	if n, err := term.PrependHistory([]byte("earlier\r\n")); err != nil || n == 0 {
		t.Fatalf("PrependHistory = %d, %v", n, err)
	}
	if _, ok := term.TextToCursor(old); ok {
		t.Fatal("read a mark on the replaced emulator")
	}
	old.Close()
	checkToCursor(t, term, term.MarkLineStart(), "prompt $")
}

func TestTextMarkConcurrent(t *testing.T) {
	term := markTerminal(t, 40, 3)
	start := term.MarkCursor()
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 50 {
			term.Feed([]byte("text\r\n"))
		}
	})
	wg.Go(func() {
		for range 50 {
			end := term.MarkCursor()
			term.TextBetween(start, end)
			end.Close()
		}
	})
	wg.Go(func() {
		term.TextToCursor(start)
		start.Close()
	})
	for i := range 20 {
		term.Resize(30+i%2, 4)
	}
	term.Close()
	wg.Wait()
}
