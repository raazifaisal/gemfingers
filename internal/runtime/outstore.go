package runtime

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"gemfingers/internal/toolerr"
)

const (
	chunkBytes  = 64 << 10
	headChunks  = 16  // The first 1 MB of an output stays when its middle goes.
	maxChunks   = 128 // 8 MB for one command.
	totalChunks = 512 // 32 MB for all commands.

	pageLines = 400
	pageBytes = 20_000
	lineBytes = 1_000
)

// outStore keeps what commands print, so that Gemini can read the middle of a
// long output without a second run. It is only in memory: a dev server that
// prints all day would write gigabytes to the disk.
//
// One mutex covers all outputs, because one that needs space takes it from
// another. Nothing else is locked while it is held.
type outStore struct {
	mu   sync.Mutex
	used int
	logs []*outLog // Oldest first.
}

type chunk struct {
	text  []byte
	lines int // line ends in text
}

// outLog is the output of one command. When it is too long, the text after its
// start goes, and later chunks use the memory again.
type outLog struct {
	store     *outStore
	chunks    []chunk
	total     int
	lines     int // line ends in total
	ended     bool
	keep      bool // Of a check: its last lines count, whatever comes before them.
	judged    bool // binary is final.
	binary    bool
	gone      bool
	cut       bool // Text is missing between chunks[:head] and chunks[head:].
	head      int
	lostLines int  // line ends in the missing text
	cleanEnd  bool // The missing text ends with a line end.
}

func (s *outStore) open() *outLog {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := &outLog{store: s}
	s.logs = append(s.logs, l)
	return l
}

func (l *outLog) write(p []byte) {
	l.store.mu.Lock()
	defer l.store.mu.Unlock()
	l.total += len(p)
	l.lines += bytes.Count(p, []byte{'\n'})
	if l.binary || l.gone {
		return
	}
	for len(p) > 0 {
		if k := len(l.chunks); k == 0 || len(l.chunks[k-1].text) == chunkBytes {
			l.grow()
		}
		c := &l.chunks[len(l.chunks)-1]
		n := min(chunkBytes-len(c.text), len(p))
		c.text = append(c.text, p[:n]...)
		c.lines += bytes.Count(p[:n], []byte{'\n'})
		p = p[n:]
	}
	if l.total >= binaryBytes {
		l.judge()
	}
}

const binaryBytes = 8 << 10

// judge decides once whether the output is binary, and then gives its memory back.
// It waits for enough bytes or for the end: two odd bytes at the start must not
// throw away what comes after them.
func (l *outLog) judge() {
	if l.judged {
		return
	}
	if l.binary, l.judged = l.looksBinary(), true; l.binary {
		l.free()
	}
}

// looksBinary is the answer for now. The caller holds the lock of the store.
func (l *outLog) looksBinary() bool {
	if l.judged || l.keep || len(l.chunks) == 0 {
		return l.binary
	}
	return isBinary(l.chunks[0].text[:min(len(l.chunks[0].text), binaryBytes)])
}

// isBinary needs a zero byte and a wrong letter: "find -print0" prints zero bytes
// too, and it is text. Together they must be more than a tenth, because a test can
// print a few odd bytes. The last letter can be incomplete.
func isBinary(p []byte) bool {
	zeros, wrong := bytes.Count(p, []byte{0}), 0
	for rest := p; zeros > 0 && len(rest) > 0; {
		r, n := utf8.DecodeRune(rest)
		if r == utf8.RuneError && n == 1 && utf8.FullRune(rest) {
			wrong++
		}
		rest = rest[n:]
	}
	return wrong > 0 && 10*(zeros+wrong) > len(p)
}

// grow adds an empty chunk. When all outputs together are at the limit, the
// oldest ended one goes. If there is none, the longest one gives up a chunk.
func (l *outLog) grow() {
	s := l.store
	if len(l.chunks) == maxChunks {
		l.chunks = append(l.chunks, chunk{text: l.evict()})
		s.used++
		return
	}
	var buffer []byte
	if s.used >= totalChunks {
		if old := slices.IndexFunc(s.logs, func(o *outLog) bool { return o.ended && len(o.chunks) > 0 }); old >= 0 {
			s.logs[old].free()
			s.logs[old].gone = true
		} else {
			longest := slices.MaxFunc(s.logs, func(a, b *outLog) int { return len(a.chunks) - len(b.chunks) })
			if len(longest.chunks) > 1 {
				buffer = longest.evict()
			}
		}
	}
	if buffer == nil && len(l.chunks) > 0 { // A short output needs less than a whole chunk.
		buffer = make([]byte, 0, chunkBytes)
	}
	l.chunks = append(l.chunks, chunk{text: buffer})
	s.used++
}

// evict drops one chunk next to the gap and returns its memory.
func (l *outLog) evict() []byte {
	first := !l.cut
	if first {
		l.cut, l.head = true, min(headChunks, len(l.chunks)/2)
	}
	at, after := l.head, true // The oldest one after the gap,
	if len(l.chunks)-l.head <= l.head {
		l.head-- // or the last one before it, when the start is longer than the rest.
		at, after = l.head, false
	}
	old := l.chunks[at]
	if after || first {
		l.cleanEnd = old.text[len(old.text)-1] == '\n'
	}
	l.lostLines += old.lines
	l.chunks = slices.Delete(l.chunks, at, at+1)
	l.store.used--
	return old.text[:0]
}

// free gives the memory back. The caller holds the lock of the store.
func (l *outLog) free() {
	l.store.used -= len(l.chunks)
	l.chunks = nil
}

// end marks the output as complete, so that it can go when others need space.
func (l *outLog) end() {
	l.store.mu.Lock()
	defer l.store.mu.Unlock()
	l.ended = true
	l.judge()
}

// drop forgets the output.
func (l *outLog) drop() {
	if l == nil {
		return
	}
	l.store.mu.Lock()
	defer l.store.mu.Unlock()
	l.free()
	l.gone = true
	l.store.logs = slices.DeleteFunc(l.store.logs, func(o *outLog) bool { return o == l })
}

// first returns a copy of the first n bytes, or fewer. Nil means that they are
// not kept.
func (l *outLog) first(n int) []byte {
	l.store.mu.Lock()
	defer l.store.mu.Unlock()
	if len(l.chunks) == 0 || l.cut && l.head == 0 {
		return nil
	}
	text := l.chunks[0].text
	return bytes.Clone(text[:min(n, len(text))])
}

func (l *outLog) isBinary() bool {
	if l == nil {
		return false
	}
	l.store.mu.Lock()
	defer l.store.mu.Unlock()
	return l.looksBinary()
}

// all returns a copy of everything that is kept. The text of a gap is not marked.
func (l *outLog) all() []byte {
	l.store.mu.Lock()
	defer l.store.mu.Unlock()
	return join(l.chunks)
}

func join(chunks []chunk) []byte {
	size := 0
	for _, c := range chunks {
		size += len(c.text)
	}
	out := make([]byte, 0, size)
	for _, c := range chunks {
		out = append(out, c.text...)
	}
	return out
}

// OutputPage says which lines of an output to show.
type OutputPage struct {
	StartLine, EndLine int    // From 1. 0: from the start, or to the end.
	Query              string // Only lines that contain this text, in any letter case.
}

// outCopy is what an output holds at one moment.
type outCopy struct {
	parts        []outPart
	total, lines int
	binary, gone bool
}

// outPart is a run of whole lines. Text that a gap cut is not in it.
type outPart struct {
	first int // The number of its first line.
	text  []byte
	lost  int    // The first line of the gap before it. 0: no gap.
	note  string // What to say about the gap.
}

// copy takes the kept text out of the store. The search and the filter for
// secret values run on the copy, because they take longer than a command should
// wait to print.
func (l *outLog) copy() outCopy {
	l.store.mu.Lock()
	defer l.store.mu.Unlock()
	out := outCopy{total: l.total, lines: l.lines, binary: l.looksBinary(), gone: l.gone}
	if len(l.chunks) == 0 {
		return out
	}
	if last := l.chunks[len(l.chunks)-1].text; last[len(last)-1] != '\n' {
		out.lines++
	}
	if !l.cut {
		out.parts = []outPart{{first: 1, text: join(l.chunks)}}
		return out
	}
	start, rest := join(l.chunks[:l.head]), join(l.chunks[l.head:])
	kept := bytes.Count(start, []byte{'\n'})
	start = start[:bytes.LastIndexByte(start, '\n')+1]
	next := kept + l.lostLines + 1
	if at := bytes.IndexByte(rest, '\n') + 1; !l.cleanEnd && at > 0 {
		rest = rest[at:]
		next++
	}
	note := fmt.Sprintf("<lines %d to %d were not kept>\n", kept+1, next-1)
	if next-1 <= kept { // One line that is longer than all that is kept.
		note = fmt.Sprintf("<the start of line %d was not kept>\n", next)
	}
	out.parts = []outPart{{first: 1, text: start}, {first: next, text: rest, lost: kept + 1, note: note}}
	return out
}

// page shows a part of the output with line numbers.
func (l *outLog) page(want OutputPage, hide HideFunc) (string, error) {
	from, to := max(want.StartLine, 1), want.EndLine
	if want.StartLine < 0 || to < 0 || to > 0 && to < from {
		return "", toolerr.New("StartLine and EndLine must be 1 or more, and EndLine must not be before StartLine")
	}
	if to == 0 {
		to = math.MaxInt
	}
	out := l.copy()
	switch {
	case out.binary:
		return binaryNote(out.total), nil
	case out.gone:
		return "", toolerr.New("This output is not kept any more, because newer outputs needed the memory. Run the command again if you need it.")
	case out.total == 0:
		return "No output from the command.", nil
	}
	query := strings.ToLower(want.Query)
	var b strings.Builder
	fmt.Fprintf(&b, "%d lines, %d bytes in total.\n", out.lines, out.total)
	shown, more, next := 0, 0, 0
	for _, part := range out.parts {
		if part.lost > 0 && more == 0 && from < part.first && to >= part.lost {
			b.WriteString(part.note)
		}
		n := part.first - 1
		text := decodeConsoleOutput([]byte(hide(part.text, 0, len(part.text))))
		for line := range strings.Lines(strings.ToValidUTF8(text, "\uFFFD")) {
			n++
			if n < from || n > to || query != "" && !strings.Contains(strings.ToLower(line), query) {
				continue
			}
			line = strings.TrimRight(line, "\r\n")
			if len(line) > lineBytes {
				line = strings.ToValidUTF8(line[:lineBytes], "") + fmt.Sprintf("... (%d bytes in this line)", len(line))
			}
			if more > 0 || shown == pageLines || b.Len()+len(line) > pageBytes {
				if more++; more == 1 {
					next = n
				}
				continue
			}
			fmt.Fprintf(&b, "%d: %s\n", n, line)
			shown++
		}
	}
	switch {
	case more > 0:
		fmt.Fprintf(&b, "<%d more; continue with StartLine %d>\n", more, next)
	case shown == 0 && query != "":
		b.WriteString("No line contains this text.\n")
	case shown == 0:
		b.WriteString("There is no such line.\n")
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

func binaryNote(total int) string {
	return fmt.Sprintf("Binary output, %d bytes. It is not shown.", total)
}

// TaskOutput reads or searches the output of a command, while it runs and after
// it has ended.
func TaskOutput(rt *Runtime, session *Session, taskID string, want OutputPage) (string, error) {
	task, err := rt.taskFor(session, taskID)
	if err != nil {
		return "", err
	}
	if task.full == nil {
		return "", toolerr.Newf("The output of %s is not captured here, because another command started this program.", task.ID)
	}
	rt.values().Refresh()
	return task.full.page(want, rt.hidePart)
}
