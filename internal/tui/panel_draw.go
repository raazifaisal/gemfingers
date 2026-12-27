package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"gemfingers/internal/i18n"
	"gemfingers/internal/trust"
)

const (
	// splitWidth is the smallest window with the menu beside the page.
	splitWidth = 70
	menuGap    = " │ "
)

// tooWide gets each line that does not fit. That is a mistake of its page. The line
// is cut, because one that wraps destroys the whole frame. Tests look here.
var tooWide = func(line string) {}

// content is what a screen shows, before it is cut to the window.
type content struct {
	p     *Panel
	w, h  int // The room for it.
	lines []pageLine
	items []item
	pick  int  // The selected item.
	start int  // The item that is selected when the page opens. -1: where the keys were before.
	focus bool // The keys go to this screen.
	foot  string
	hot   []hotkey
	typed int // The line with the text of the text field. Zero: there is none.
}

type pageLine struct {
	text  string
	spans []span
}

// span is where an item is in its line.
type span struct{ item, from, to int }

type hotkey struct {
	key, label string
	act        func() tea.Cmd
}

// item is something that the owner can select.
type item struct {
	key    string // To find the item again when the list changes. See content.
	label  string // For a button.
	enter  func() tea.Cmd
	side   func(step int) tea.Cmd // Left and right.
	verb   string                 // What Enter does, for the last line.
	quiet  bool                   // Enter only explains, so the last line does not offer it.
	about  string                 // Under the page while it is selected.
	button bool
	plain  bool // A button that is not the one to press, or only one of several.
	line   int
}

type panelHit struct {
	hitBox
	menu  bool
	index int
	key   string // Of the item.
}

// maxMarks is how many marks a letter can have. Real languages need no more, and a
// terminal draws a high pile of them over the lines around it.
const maxMarks = 3

// visible is trust.Visible, without what makes a text cover others or lets terminals
// disagree about its width: piles of marks, the signs that only change how an emoji
// looks, and flags, which are two letters.
func visible(text string) string {
	var out strings.Builder
	marks, last := 0, ' '
	for _, r := range trust.Visible([]byte(text)) {
		switch {
		case r == 0xFE0E || r == 0xFE0F || r >= 0x1F3FB && r <= 0x1F3FF:
			continue
		case r >= 0x1F1E6 && r <= 0x1F1FF:
			r, marks = 'A'+r-0x1F1E6, 0
		case !unicode.Is(unicode.M, r):
			if marks = 0; joins(last, r) {
				fmt.Fprintf(&out, "<U+%04X>", r)
				last = '>'
				continue
			}
		default:
			if marks++; marks > maxMarks {
				fmt.Fprintf(&out, "<U+%04X>", r)
				continue
			}
		}
		out.WriteRune(r)
		last = r
	}
	return out.String()
}

// joins reports whether a letter has no place of its own after the last one. Terminals do
// not agree about the width of such a pair, so a long row of them breaks the frame.
func joins(last, r rune) bool {
	if r < 0x80 && last < 0x80 || r == '\n' || r == '\t' {
		return false
	}
	if last == '\n' || last == '\t' {
		last = ' '
	}
	own := visibleWidth(string(r))
	return own == 0 || visibleWidth(string(last)+string(r)) != visibleWidth(string(last))+own
}

// exact is a text of which the owner must see each letter, such as a command. Unlike
// visible, it leaves nothing out and changes nothing: what a terminal could hide, join, or
// draw like something else is written as its number.
func exact(text string) string {
	var out strings.Builder
	last := ' '
	for _, r := range trust.Visible([]byte(text)) {
		switch {
		case r == '\t':
			out.WriteString("    ")
			last = ' '
			continue
		case r >= 0x1F1E6 && r <= 0x1F1FF, r >= 0x1F3FB && r <= 0x1F3FF, joins(last, r): // Flags and skin tones.
			fmt.Fprintf(&out, "<U+%04X>", r)
			last = '>'
			continue
		}
		out.WriteRune(r)
		last = r
	}
	return out.String()
}

// clean makes a text of somebody else fit for one line: Gemini, a client, or a file
// chose it, and a terminal obeys some characters.
func clean(text string) string {
	return strings.TrimSpace(strings.NewReplacer("\n", " ", "\t", " ").Replace(visible(text)))
}

// nameOf is the name of an app or a phone, which can be as long as its maker wants.
func nameOf(name string) string {
	const width = 40
	if letters := []rune(name); len(letters) > 10*width {
		name = string(letters[:10*width]) // The rest only takes time.
	}
	return short(clean(name), width)
}

// cleanLines is clean for a text of several lines.
func cleanLines(text string) string {
	return strings.TrimRight(strings.ReplaceAll(visible(text), "\t", "    "), "\n ")
}

// wrapWords breaks a text into lines at spaces and between Chinese letters. Unlike
// wrapPlain it never breaks at a hyphen: addresses, folders and flags have them.
func wrapWords(text string, width int) (lines []string) {
	width = max(width, 2)
	for line := range strings.SplitSeq(text, "\n") {
		now := ""
		for _, word := range pieces(line) {
			if visibleWidth(now+word) <= width {
				now += word
				continue
			}
			if now = strings.TrimRight(now, " "); now != "" {
				lines = append(lines, now)
			}
			for now = strings.TrimLeft(word, " "); visibleWidth(now) > width; {
				part := ansi.Truncate(now, width, "")
				lines, now = append(lines, part), strings.TrimPrefix(now, part)
			}
		}
		lines = append(lines, now)
	}
	return lines
}

// pieces are the parts of a line that stay together: words, spaces, and Chinese
// letters with the punctuation that belongs to them.
func pieces(line string) (out []string) {
	const open, closed = "（“《", "，。、；：？！）”》"
	last := rune(0)
	for _, r := range line {
		wide := visibleWidth(string(r)) == 2
		together := visibleWidth(string(r)) == 0 || strings.ContainsRune(closed, r) || strings.ContainsRune(open, last) ||
			!wide && visibleWidth(string(last)) != 2 && (r == ' ') == (last == ' ')
		if len(out) == 0 || !together {
			out = append(out, string(r))
		} else {
			out[len(out)-1] += string(r)
		}
		last = r
	}
	return out
}

// short cuts a text to a width and shows that something is missing.
func short(text string, width int) string {
	if visibleWidth(text) <= width {
		return text
	}
	return ansi.Truncate(text, max(width, 1), "…")
}

func (c *content) style() lipgloss.Style  { return ensureRenderer(c.p.renderer).NewStyle() }
func (c *content) plain() lipgloss.Style  { return c.style() }
func (c *content) bold() lipgloss.Style   { return c.style().Bold(true) }
func (c *content) accent() lipgloss.Style { return c.style().Bold(true).Foreground(colorAccent) }
func (c *content) muted() lipgloss.Style  { return c.style().Foreground(colorMuted) }
func (c *content) red() lipgloss.Style    { return c.style().Bold(true).Foreground(colorError) }

func (c *content) add(text string, spans ...span) {
	if visibleWidth(text) > c.w {
		tooWide(text)
		text = clampWidth(text, c.w)
	}
	c.lines = append(c.lines, pageLine{text: text, spans: spans})
}

func (c *content) blank() { c.add("") }

// text adds a text and wraps it.
func (c *content) text(style lipgloss.Style, text string) {
	for _, line := range styleLines(wrapWords(text, c.w), style) {
		c.add(line)
	}
}

// pair adds a label and what belongs to it. Each text begins on a line of its own.
func (c *content) pair(labelWidth int, label string, texts ...string) {
	label = c.muted().Render(padRightCells(label, labelWidth))
	for _, text := range texts {
		for _, line := range wrapWords(text, c.w-labelWidth) {
			c.add(label + line)
			label = strings.Repeat(" ", labelWidth)
		}
	}
}

// row adds an item with one line or more. The lines must fit in the width without
// the first two columns.
func (c *content) row(it item, lines ...string) {
	index := len(c.items)
	it.line = len(c.lines)
	c.items = append(c.items, it)
	for i, line := range lines {
		if visibleWidth(line) > c.w-2 {
			tooWide(line)
			line = clampWidth(line, c.w-2)
		}
		if c.focus && index == c.pick {
			mark := "  "
			if i == 0 {
				mark = "▸ "
			}
			style := c.style().Background(colorHighlightBg).Foreground(colorHighlightFg).Bold(true)
			c.add(style.Render(padRightCells(mark+ansi.Strip(line), c.w)), span{index, 0, c.w})
		} else {
			c.add("  "+line, span{index, 0, c.w})
		}
	}
}

// buttons adds items beside each other.
func (c *content) buttons(items ...item) { c.inline("", items...) }

// inline is buttons after a text.
func (c *content) inline(before string, items ...item) {
	specs := make([]buttonSpec, len(items))
	for i, it := range items {
		specs[i] = buttonSpec{label: it.label, focused: c.focus && len(c.items)+i == c.pick, primary: i == 0 && !it.plain}
	}
	indent := visibleWidth(before)
	rows, hits := renderButtons(c.p.renderer, specs, c.w-indent)
	first := len(c.items)
	for i := range items {
		items[i].button, items[i].line = true, len(c.lines)+hits[i].row
		c.items = append(c.items, items[i])
	}
	for y, row := range rows {
		var spans []span
		for i, hit := range hits {
			if hit.row == y {
				spans = append(spans, span{first + i, indent + hit.x0, indent + hit.x1})
			}
		}
		c.add(before+row, spans...)
		before = strings.Repeat(" ", indent)
	}
}

func (c *content) box(input textinput.Model) {
	c.typed = len(c.lines) + 1 // Under the upper edge.
	for line := range strings.SplitSeq(renderInputBox(c.p.renderer, input, true, c.w), "\n") {
		c.add(line)
	}
}

// beside is the item on the next line, or on the one before.
func (c *content) beside(down bool) int {
	now := c.items[c.pick].line
	if down {
		for i, it := range c.items {
			if it.line > now {
				return i
			}
		}
		return min(c.pick+1, len(c.items)-1)
	}
	for i := c.pick - 1; i >= 0; i-- {
		if line := c.items[i].line; line < now {
			for i > 0 && c.items[i-1].line == line {
				i--
			}
			return i
		}
	}
	return max(c.pick-1, 0)
}

// size is the window. Some terminals do not say it at once.
func (p *Panel) size() (width, height int) {
	width, height = p.width, p.height
	if width <= 0 {
		width = 80
	}
	if height <= 0 {
		height = 24
	}
	return width, height
}

// split reports whether the menu is beside this screen.
func (p *Panel) split(s *screen) bool {
	width, _ := p.size()
	return width >= splitWidth && (s.full == nil || !s.full(width))
}

func (p *Panel) menuWidth() int {
	width := 0
	for _, name := range pageNames {
		width = max(width, visibleWidth(i18n.T(name, nil))+2)
	}
	return width
}

// room is the space for the screen in view: its columns, and its lines between the
// title and the last line. rules are the two lines that are left out in a low window.
func (p *Panel) room(s *screen) (margin, width, rows int, rules bool) {
	width, height := p.size()
	if width >= 30 {
		margin = 1
	}
	width -= 2*margin + 1
	if p.split(s) {
		width -= p.menuWidth() + visibleWidth(menuGap)
	}
	need := 8
	if s.rows != nil {
		need = s.rows(width)
	}
	if rules = height-4 >= need; rules {
		return margin, max(width, 1), height - 4, true
	}
	return margin, max(width, 1), max(height-2, 0), false
}

// content builds the screen in view.
func (p *Panel) content() *content {
	s := p.top()
	_, width, rows, _ := p.room(s)
	build := func() *content {
		c := &content{p: p, w: width, h: rows, pick: s.pick, start: -1, focus: !p.inMenu()}
		s.build(c)
		n := 0
		for i := range c.items { // A button has its label, and a row without a key its place.
			it := &c.items[i]
			if it.key == "" {
				it.key = it.label
			}
			if it.key == "" {
				it.key = strconv.Itoa(n)
			}
			if !strings.HasPrefix(it.key, askKey) {
				n++
			}
		}
		return c
	}
	c := build()
	if s.fresh && c.focus && len(c.items) > 0 { // Not before the first report is there.
		if s.fresh = false; c.start >= 0 {
			s.pick, s.free, s.key = c.start, false, ""
			c = build()
		}
	}
	if pick := s.same(c); pick != s.pick {
		s.pick = pick
		c = build()
	}
	if s.key, s.seen = "", s.pick; c.focus && len(c.items) > 0 {
		s.key = c.items[s.pick].key
	}
	return c
}

// keys are the items in their order.
func (c *content) keys() []string {
	keys := make([]string, len(c.items))
	for i, it := range c.items {
		keys[i] = it.key
	}
	return keys
}

// same finds the selected item again when the list has changed since the last look:
// Enter is for what the owner saw, and never for a request that came to its place. When
// a request has gone, it is for the first item, and not for a button that came there.
// The same is true when the end of the list has gone, such as the last app: the button
// that is last now can open a new connection.
func (s *screen) same(c *content) int {
	pick := min(s.pick, max(len(c.items)-1, 0))
	if s.key == "" || s.pick != s.seen { // The owner has moved.
		return pick
	}
	if pick < len(c.items) && c.items[pick].key == s.key {
		return pick
	}
	if i := slices.IndexFunc(c.items, func(it item) bool { return it.key == s.key }); i >= 0 {
		return i
	}
	if len(c.items) > 0 && (s.pick >= len(c.items) || strings.HasPrefix(s.key, askKey) || strings.HasPrefix(c.items[pick].key, askKey)) {
		return max(slices.IndexFunc(c.items, func(it item) bool { return !strings.HasPrefix(it.key, askKey) }), 0)
	}
	return pick
}

// View implements tea.Model.
func (p *Panel) View() string {
	if p.done {
		return ""
	}
	lines, hits := p.frame()
	p.hits = hits
	return strings.Join(lines, "\n")
}

func (p *Panel) frame() (lines []string, hits []panelHit) {
	s := p.top()
	split := p.split(s)
	margin, room, rows, rules := p.room(s)
	width, height := p.size()
	c := p.content()
	if p.inMenu() && !split {
		c.lines, c.items, c.foot = p.narrowMenu(), nil, ""
		s = &screen{}
	}

	inner := width - 2*margin
	left := strings.Repeat(" ", margin)
	put := func(text string) { lines = append(lines, clampWidth(left+text, width)) }
	rule := c.style().Foreground(colorBorderMuted).Render(strings.Repeat("─", max(inner, 0)))
	state := p.serverMark(c)
	put(padRightCells(c.accent().Render("GemFingers"), max(inner-visibleWidth(state), 0)) + state)
	if rules {
		put(rule)
	}

	foot := p.footLines(c, room, rows)
	view := rows - len(foot)
	s.follow(c, view)
	end := min(s.top+view, len(c.lines))
	var bar []string
	if len(c.lines) > view {
		bar = renderScrollbarColumn(p.renderer, s.top, view, len(c.lines))
	}
	column := margin
	if split {
		column += p.menuWidth() + visibleWidth(menuGap)
	}
	for y := range rows {
		text, menu := "", ""
		if split {
			menu = strings.Repeat(" ", p.menuWidth())
			if y < pageCount {
				menu = p.menuLine(c, y)
				hits = append(hits, panelHit{hitBox{x0: 0, x1: column, y0: len(lines), y1: len(lines) + 1}, true, y, ""})
			}
			menu += c.style().Foreground(colorBorderMuted).Render(menuGap)
		}
		switch at := s.top + y; {
		case y >= view:
			text = foot[y-view]
		case at < end:
			text = c.lines[at].text
			for _, span := range c.lines[at].spans {
				key := ""
				if span.item < len(c.items) {
					key = c.items[span.item].key
				}
				hits = append(hits, panelHit{hitBox{x0: column + span.from, x1: column + span.to, y0: len(lines), y1: len(lines) + 1}, p.inMenu() && !split, span.item, key})
			}
		}
		if y < len(bar) {
			text = padRightCells(text, room) + " " + bar[y]
		}
		put(menu + text)
	}
	if rules {
		put(rule)
	}
	put(p.keyLine(c, s, inner))
	return lines[:min(len(lines), height)], hits
}

// follow keeps the selected item in view, and the end of the page at the bottom.
func (s *screen) follow(c *content, view int) {
	if c.typed > 0 && !s.free { // Also what is wrong with the text, which stands under it.
		s.top = min(max(len(c.lines)-view, 0), c.typed)
	}
	if len(c.items) > 0 && c.focus && !s.free {
		first := c.items[c.pick].line
		last := first
		for i := first; i < len(c.lines); i++ {
			for _, span := range c.lines[i].spans {
				if span.item == c.pick {
					last = i
				}
			}
		}
		if c.pick == 0 && last < view {
			first = 0 // With the first item comes the text over it.
		}
		s.top = min(max(s.top, last-view+1), first)
	}
	s.top, s.view = max(min(s.top, len(c.lines)-view), 0), view
}

func (p *Panel) serverMark(c *content) string {
	switch p.report.Server {
	case Running:
		return c.style().Foreground(colorSelected).Render("●") + " " + i18n.T("panel.running", nil)
	case Stopped:
		return c.muted().Render("○ " + i18n.T("panel.stopped", nil))
	case Old:
		return c.red().Render("! " + i18n.T("panel.old", nil))
	case Silent:
		if p.busy != "" {
			return c.muted().Render("…")
		}
		return c.red().Render("! " + i18n.T("panel.silent", nil))
	case Foreign:
		return c.red().Render("! " + i18n.T("panel.foreign", nil))
	}
	return c.muted().Render("…")
}

func (p *Panel) menuLine(c *content, page int) string {
	name := padRightCells("  "+i18n.T(pageNames[page], nil), p.menuWidth())
	switch {
	case page != p.page:
		return name
	case p.inMenu():
		return c.style().Background(colorHighlightBg).Foreground(colorHighlightFg).Bold(true).Render("▸" + name[1:])
	}
	return c.accent().Render("▸" + name[1:])
}

// narrowMenu is the menu over the whole window. Beside each name is the most
// important thing of its page.
func (p *Panel) narrowMenu() []pageLine {
	_, room, _, _ := p.room(&screen{})
	c := &content{p: p, w: room, pick: p.page, focus: true}
	for i, name := range pageNames {
		about := ""
		if p.report.Server != Unknown {
			about = p.summary(i)
		}
		width := p.menuWidth()
		c.row(item{}, padRightCells(i18n.T(name, nil), width)+c.muted().Render(short(about, room-2-width)))
	}
	return c.lines
}

// lowRows is the smallest number of lines with room for a text under the page.
const lowRows = 4

// covered reports whether what happened stands in place of the page, because the
// window is too low for both.
func (p *Panel) covered() bool {
	_, _, rows, _ := p.room(p.top())
	return p.note != "" && p.busy == "" && rows < lowRows
}

// footLines are under the page: what happened, or what the selected item means.
func (p *Panel) footLines(c *content, width, rows int) []string {
	text, style := c.foot, c.muted()
	if len(c.items) > 0 && c.focus && c.items[c.pick].about != "" {
		text = c.items[c.pick].about
	}
	switch {
	case p.busy != "":
		text, style = p.busy, c.plain()
	case p.note != "" && p.failed:
		text, style = "! "+cleanLines(p.note), c.red()
	case p.note != "":
		text, style = "✓ "+cleanLines(p.note), c.plain()
	}
	most, over := rows*2/3-1, []string{""}
	if rows < lowRows {
		over = nil
		switch {
		case p.busy != "":
			most = min(rows, 1)
		case p.note != "":
			most = rows
		default:
			return nil
		}
	}
	if text == "" || most <= 0 {
		return nil
	}
	lines := wrapWords(text, width)
	if len(lines) > most {
		lines = lines[:most]
		lines[most-1] = clampWidth(lines[most-1], width-1) + "…"
	}
	return append(over, styleLines(lines, style)...)
}

// keyLine says which keys do something here. In a narrow window, the ones that most
// people know go first.
func (p *Panel) keyLine(c *content, s *screen, width int) string {
	type hint struct {
		text string
		rank int // The highest one goes first.
	}
	var hints []hint
	add := func(rank int, key, label string) { hints = append(hints, hint{key + " " + label, rank}) }
	word := func(key string) string { return i18n.T("panel.key_"+key, nil) }
	switch {
	case p.top().input != nil:
		add(0, "Enter", word("save"))
		add(0, "Esc", word("back"))
		add(1, "Ctrl+C", word("close"))
	case p.inMenu():
		add(3, "↑↓", word("move"))
		add(2, "Enter", word("open"))
		if p.split(p.top()) {
			for _, hot := range c.hot {
				add(1, hot.key, hot.label)
			}
		}
		add(0, "q", word("close"))
	default:
		if len(c.items) > 1 || len(c.lines) > c.h {
			add(3, "↑↓", word("move"))
		}
		if len(c.items) > 0 {
			it := c.items[c.pick]
			if it.side != nil {
				add(2, "←→", word("change"))
			} else if it.enter != nil && !it.quiet {
				verb := it.verb
				if verb == "" {
					verb = word("choose")
				}
				add(2, "Enter", verb)
			}
		}
		for _, hot := range c.hot {
			add(1, hot.key, hot.label)
		}
		add(0, "Esc", word("back"))
		add(0, "q", word("close"))
	}
	for {
		texts, worst := make([]string, len(hints)), 0
		for i, h := range hints {
			texts[i] = h.text
			if h.rank >= hints[worst].rank {
				worst = i
			}
		}
		line := strings.Join(texts, " · ")
		if visibleWidth(line) <= width || len(hints) <= 1 {
			return c.muted().Render(short(line, width))
		}
		hints = append(hints[:worst], hints[worst+1:]...)
	}
}
