package runtime

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	maxReturnBytes = 10_240
	edgeBytes      = 4_000
	ringBytes      = 16 * 1024
	// hideMargin is how much text around a cut the filter for secret values sees.
	hideMargin = 8 * 1024
)

// outputLog keeps the start and the end of what a command prints. A result never
// shows more than that. The whole output is in outLog.
type outputLog struct {
	head  []byte // the first edgeBytes
	ring  []byte // the last ringBytes
	next  int    // where the next byte goes when ring is full
	total int
	lines int // line ends in total
}

func (o *outputLog) write(p []byte) {
	o.total += len(p)
	o.lines += bytes.Count(p, []byte{'\n'})
	o.head = append(o.head, p[:min(edgeBytes-len(o.head), len(p))]...)
	p = p[max(0, len(p)-ringBytes):]
	room := min(ringBytes-len(o.ring), len(p))
	o.ring = append(o.ring, p[:room]...)
	for p = p[room:]; len(p) > 0; {
		n := copy(o.ring[o.next:], p)
		o.next = (o.next + n) % ringBytes
		p = p[n:]
	}
}

// last returns a copy of the last n bytes, or fewer if ring holds fewer.
func (o *outputLog) last(n int) []byte {
	n = min(n, len(o.ring))
	out := make([]byte, 0, n)
	if fromStart := o.next; n > fromStart {
		out = append(out, o.ring[len(o.ring)-(n-fromStart):]...)
		return append(out, o.ring[:fromStart]...)
	}
	return append(out, o.ring[o.next-n:o.next]...)
}

// stored returns what is left of the output: the start and the end when it was
// long. A line that the gap cuts does not run into the next one.
func (o *outputLog) stored() []byte {
	if o.total <= ringBytes {
		return o.last(ringBytes)
	}
	return append(append(bytes.Clone(o.head), '\n'), o.last(ringBytes)...)
}

// text is the output as a result shows it. cut says that a part is missing.
func (t *Task) outputText() (text string, cut bool) {
	o := &t.output
	switch {
	case t.full.isBinary():
		return binaryNote(o.total), false
	case o.total <= ringBytes:
		return t.formatOutput(o.last(ringBytes))
	}
	head := t.full.first(edgeBytes + hideMargin)
	if len(head) < edgeBytes {
		head = o.head
	}
	tail := o.last(ringBytes)
	return t.joinEdges(head, tail, o.total, o.lines), true
}

func (t *Task) formatOutput(raw []byte) (text string, cut bool) {
	if len(raw) <= maxReturnBytes {
		text = t.show(raw, 0, len(raw), "\uFFFD")
		if len(text) <= maxReturnBytes || len(raw) <= 2*edgeBytes { // There is no middle to cut.
			return text, false
		}
	}
	return t.joinEdges(raw, raw, len(raw), bytes.Count(raw, []byte{'\n'})), true
}

// show returns a part of an output for Gemini: without secret values, and with
// bad in the place of what is not UTF-8.
func (t *Task) show(raw []byte, from, to int, bad string) string {
	return strings.ToValidUTF8(decodeConsoleOutput([]byte(t.rt.hidePart(raw, from, to))), bad)
}

// joinEdges shows the first and the last edgeBytes of an output and says what is
// missing between them. head and tail hold more than that, for the filter. total
// and lines count the whole output.
func (t *Task) joinEdges(head, tail []byte, total, lines int) string {
	start := max(0, len(tail)-edgeBytes)
	first, last, headMark, tailMark := wholeLines(head[:min(edgeBytes, len(head))], tail[start:])
	lines -= bytes.Count(first, []byte{'\n'}) + bytes.Count(last, []byte{'\n'})
	missing := fmt.Sprintf("%d lines (%d bytes)", lines, total-len(first)-len(last))
	if lines == 0 {
		missing = fmt.Sprintf("%d bytes of one line", total-len(first)-len(last))
	}
	return t.show(head, 0, len(first), "") + headMark +
		fmt.Sprintf("<%s cut here. Read or search them: manage_task Action \"output\", TaskId \"%s\", with StartLine or Query.>\n", missing, t.ID) +
		tailMark + t.show(tail, len(tail)-len(last), len(tail), "")
}

// wholeLines moves the cut to line ends, because a part of a line looks like a
// real one. A long line would take most of the text with it, so it is cut
// inside, and the marks show that.
func wholeLines(head, tail []byte) (wholeHead, wholeTail []byte, headMark, tailMark string) {
	headMark, tailMark = "...\n", "..."
	if end := bytes.LastIndexByte(head, '\n') + 1; end >= len(head)/2 {
		head, headMark = head[:end], ""
	}
	if start := bytes.IndexByte(tail, '\n') + 1; start > 0 && start <= len(tail)/2 {
		tail, tailMark = tail[start:], ""
	}
	return head, tail, headMark, tailMark
}

// tail returns the last limit characters after byte from, for a command that
// still runs.
func (t *Task) tail(limit, from int) string {
	if t.full.isBinary() {
		return binaryNote(t.output.total)
	}
	fresh := t.output.total - from
	raw := t.output.last(ringBytes)
	size := min(limit*utf8.UTFMax, fresh, len(raw))
	runes := []rune(t.show(raw, len(raw)-size, len(raw), "\uFFFD"))
	if len(runes) <= limit && size == fresh {
		return string(runes)
	}
	text := string(runes[max(0, len(runes)-limit):])
	mark := "..."
	if start := strings.IndexByte(text, '\n') + 1; start > 0 && start <= len(text)/2 {
		text, mark = text[start:], ""
	}
	return "<earlier output is not shown>\n" + mark + text
}
