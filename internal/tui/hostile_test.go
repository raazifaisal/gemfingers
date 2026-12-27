package tui

import (
	"strings"
	"testing"
	"time"
	"unicode"

	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/phone"
)

// hostileNames are names that an app or a file can have.
var hostileNames = map[string]string{
	"codes":         evil + "\x1b]0;title\x07\x1b[31mred\x9b2J",
	"lines":         "one\ntwo\r\n\nthree\u2028four\vfive",
	"right to left": "\u202e\u2066 שלום 12 مرحبا \u200fabc",
	"wide":          strings.Repeat("很长的名字", 2000),
	"narrow":        strings.Repeat("W", 10000),
	"marks":         "e" + strings.Repeat("\u0301", 10000),
	"many marks":    strings.Repeat("e\u0301\u0323\u0302\u0308\u0300\u031b\u0327", 30),
	"emoji":         strings.Repeat("👍🏽❤️🇮🇳1️⃣👨‍👩‍👧", 20),
	"empty":         "\u200b",
	"joined":        strings.Repeat("\u1100", 400) + strings.Repeat("\u0d4e", 30) + "x",
}

// simpleWidth is the width in a terminal that does not join letters.
func simpleWidth(text string) (width int) {
	for _, r := range text {
		width += visibleWidth(string(r))
	}
	return width
}

func TestHostileNamesOnEveryPage(t *testing.T) {
	for what, name := range hostileNames {
		for _, language := range []string{"en", "zh"} {
			for _, size := range [][2]int{{80, 24}, {50, 20}, {20, 5}} {
				if (language == "zh") != (size[0] == 80) {
					continue // TestEveryScreenFitsTheWindow has the others.
				}
				f := pretendServer(t)
				r := &f.report
				r.Settings.Config.Language = language
				i18n.Set(language)
				r.Phones = []phone.Phone{{Name: name, Added: name}, {Name: "iPhone", Added: "2026-12-26"}}
				// The server cuts these, but an older one may not.
				r.State.Apps = instance.Apps{N: 1, First: []instance.App{{ID: "a", Name: name, Since: time.Now()}}}
				asking := instance.Asking{ID: "x", Code: "ABCD EFGH", Name: name, Host: "example.com", Since: time.Now()}
				r.State.Asking = []instance.Asking{asking}
				r.State.Pairing, r.State.Auto = time.Now().Add(time.Minute), true
				everyScreen(t, f, size[0], size[1], func(p *Panel, where string) {
					where = language + " " + what + ", " + where
					view := checkFrame(t, p, where)
					marks := 0
					for _, line := range strings.Split(view, "\n") {
						if simpleWidth(line) > p.width {
							t.Errorf("%s: %d columns in a simple terminal: %q", where, simpleWidth(line), line)
						}
						for _, r := range line {
							if marks++; !unicode.Is(unicode.M, r) {
								marks = 0
							} else if marks > maxMarks {
								t.Fatalf("%s: too many marks over one letter: %.200q", where, line)
							}
						}
					}
				})
				if p := openPanel(f, size[0], size[1]); size[0] == 80 {
					for _, page := range []int{pageStatus, pageGemini, pagePhone} {
						p.show(page)
						if n := len(p.content().lines); n > 60 {
							t.Errorf("%s: %s has %d lines", what, pageNames[page], n)
						}
					}
					for title, ask := range map[string]func(){
						tr("remove_title", "name", nameOf(name)):     func() { p.askRemove(name) },
						tr("disconnect_title", "name", nameOf(name)): func() { p.askDisconnect(r.State.Apps.First[0]) },
						"A B C D E F G H":                            func() { p.askApp(asking) },
					} {
						p.stack = nil
						ask()
						if view := p.words(); !strings.Contains(view, strings.Join(strings.Fields(title), " ")) || !strings.Contains(view, tr("cancel")) {
							t.Errorf("%s: %q is not in view:\n%s", what, title, plain(p.View()))
						}
					}
				}
				if t.Failed() {
					t.FailNow()
				}
			}
		}
	}
}

func TestNameOf(t *testing.T) {
	for name, want := range map[string]string{
		"Gemini":                               "Gemini",
		"राज़ी का फ़ोन":                        "राज़ी का फ़ोन", // Real letters have marks too.
		"Điện thoại":                           "Điện thoại",
		"❤️":                                   "❤",
		"👍🏽":                                   "👍",
		"🇮🇳 x":                                 "IN x",
		"a\nb":                                 "a b",
		"\x1b[2J":                              "<U+001B>[2J",
		strings.Repeat("名", 30):                strings.Repeat("名", 19) + "…",
		"e" + "\u0301\u0301\u0301\u0301\u0301": "e\u0301\u0301\u0301<U+0301><U+0301>",
	} {
		if got := nameOf(name); got != want {
			t.Errorf("%q is %q, not %q", name, got, want)
		}
	}
}
