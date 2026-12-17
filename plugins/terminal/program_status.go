package terminal

import (
	"cmp"
	"encoding/base64"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ProgramState is what a program reports about its work through OSC 7501.
type ProgramState uint8

const (
	ProgramIdle    ProgramState = iota + 1 // waiting for the next instruction
	ProgramWorking                         // work in progress
	ProgramBlocked                         // needs the user's help
	ProgramDone                            // a result is ready
	ProgramError                           // failed and stopped
)

// ProgramStatus is one record of the [Program Status Protocol]. A program
// can report several jobs, each with its own ID. Title and Message are
// decoded, untrusted plain text from the program.
//
// [Program Status Protocol]: https://www.superlogical.com/rex/docs/build/program-status
type ProgramStatus struct {
	ID      string // slash-separated path, empty for the root
	State   ProgramState
	Kind    string // for ProgramBlocked: "permission", "question", "auth" or ""
	App     string // program identifier, inherited from the nearest ancestor that sets it
	Title   string
	Message string
	// Progress is a percentage (0 to 100) for ProgramWorking or
	// ProgramBlocked. HasProgress distinguishes zero from unknown.
	Progress    int
	HasProgress bool
}

// ProgramStatuses returns a copy of the records reported to this terminal,
// ordered by ID. Set Options.OnProgramStatus to enable tracking and answer
// queries. Without it, or with no records, ProgramStatuses returns nil.
// A new prompt (OSC 133 A) or the end of the session drops working and
// blocked records. A full terminal reset drops them all.
func (t *Terminal) ProgramStatuses() []ProgramStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.prompt.programs == nil {
		return nil
	}
	return slices.Clone(t.prompt.programs.last)
}

const (
	programPrefix      = "7501;"
	maxProgramSequence = 4096
	programReply       = "\x1b]7501;?:states=idle,working,done,blocked,error:kinds=permission,question,auth\x1b\\"
)

// Keep the reported App in the records. An ancestor's next report can
// change what a child inherits without touching the child's record.
type programTracker struct {
	records map[string]programRecord
	serial  uint64
	dirty   bool
	last    []ProgramStatus
}

type programRecord struct {
	ProgramStatus
	updated uint64
}

func (p *programTracker) report(body string) {
	s, ok := parseProgramStatus(body)
	if !ok {
		return
	}
	if s.State == 0 { // clear
		for id := range p.records {
			if s.ID == "" || id == s.ID || strings.HasPrefix(id, s.ID+"/") {
				delete(p.records, id)
				p.dirty = true
			}
		}
		return
	}
	if p.records == nil {
		p.records = make(map[string]programRecord)
	}
	old, exists := p.records[s.ID]
	if !exists && len(p.records) == 256 {
		oldest := ""
		earliest := p.serial
		for id, r := range p.records {
			if r.updated <= earliest {
				oldest, earliest = id, r.updated
			}
		}
		delete(p.records, oldest)
	}
	p.serial++
	p.records[s.ID] = programRecord{s, p.serial}
	p.dirty = p.dirty || s != old.ProgramStatus
}

func (p *programTracker) expire() {
	for id, r := range p.records {
		if r.State == ProgramWorking || r.State == ProgramBlocked {
			delete(p.records, id)
			p.dirty = true
		}
	}
}

// changes publishes at most once per chunk, even when several reports
// replace each other or a record is cleared and restored.
func (p *programTracker) changes() ([]ProgramStatus, bool) {
	if !p.dirty {
		return nil, false
	}
	p.dirty = false
	next := slices.Grow([]ProgramStatus(nil), len(p.records))
	for id, r := range p.records {
		s := r.ProgramStatus
		for s.App == "" && id != "" {
			id = id[:max(0, strings.LastIndexByte(id, '/'))]
			s.App = p.records[id].App
		}
		next = append(next, s)
	}
	slices.SortFunc(next, func(a, b ProgramStatus) int { return cmp.Compare(a.ID, b.ID) })
	if slices.Equal(next, p.last) {
		return nil, false
	}
	p.last = next
	return slices.Clone(next), true
}

// parseProgramStatus checks the whole report before replacing any record.
// A valid clear has a zero State. A missing id addresses the root, but a
// malformed id must never fall back to it.
func parseProgramStatus(body string) (ProgramStatus, bool) {
	var s ProgramStatus
	var state, progress string
	for pair := range strings.SplitSeq(body, ":") {
		key, value, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if len(key) > 16 {
			return s, false
		}
		if key == "id" && !programID(value) {
			return s, false
		}
		if key == "app" && len(value) > 32 ||
			key == "title" && len(value) > 256 ||
			key == "msg" && len(value) > 2732 {
			return s, false
		}
		if strings.IndexFunc(value, func(r rune) bool {
			return !programChar(r) && r != ',' && r != '/' && r != '='
		}) >= 0 {
			continue
		}
		switch key {
		case "state":
			state = value
		case "id":
			s.ID = value
		case "kind":
			s.Kind = value
		case "progress":
			progress = value
		case "app":
			s.App = value
		case "title":
			s.Title, ok = programText(value, 192)
		case "msg":
			s.Message, ok = programText(value, 2048)
		}
		if !ok {
			return s, false
		}
	}
	switch state {
	case "idle":
		s.State = ProgramIdle
	case "working":
		s.State = ProgramWorking
	case "blocked":
		s.State = ProgramBlocked
	case "done":
		s.State = ProgramDone
	case "error":
		s.State = ProgramError
	case "clear":
		return s, true
	default:
		return s, false
	}
	if strings.ContainsAny(s.App, ",/=") {
		s.App = ""
	}
	if s.State != ProgramBlocked || (s.Kind != "permission" && s.Kind != "question" && s.Kind != "auth") {
		s.Kind = ""
	}
	if s.State == ProgramWorking || s.State == ProgramBlocked {
		if n, err := strconv.ParseUint(progress, 10, 8); err == nil && n <= 100 {
			s.Progress, s.HasProgress = int(n), true
		}
	}
	return s, true
}

func programChar(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' ||
		r == '_' || r == '.' || r == '+' || r == '-'
}

func programID(id string) bool {
	if len(id) > 128 || strings.Count(id, "/") >= 8 {
		return false
	}
	for part := range strings.SplitSeq(id, "/") {
		if part == "" || len(part) > 32 || strings.IndexFunc(part, func(r rune) bool { return !programChar(r) }) >= 0 {
			return false
		}
	}
	return true
}

func programText(value string, limit int) (string, bool) {
	encoding := base64.StdEncoding
	if !strings.HasSuffix(value, "=") {
		encoding = base64.RawStdEncoding
	}
	b, err := encoding.DecodeString(value)
	if err != nil || len(b) > limit || !utf8.Valid(b) {
		return "", false
	}
	text := string(b)
	return text, strings.IndexFunc(text, unicode.IsControl) < 0
}
