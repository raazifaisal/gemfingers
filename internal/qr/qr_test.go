package qr

import (
	"regexp"
	"strings"
	"testing"

	"rsc.io/qr"
)

// The squares on the screen are the squares of the code, dark on light, with a
// white border, whatever the colors of the terminal are.
func TestLinesShowTheCode(t *testing.T) {
	const text = "https://my-long-computer-name.tail00abc0.ts.net:8444/enroll#12345678"
	code, err := qr.Encode(text, qr.L)
	if err != nil {
		t.Fatal(err)
	}
	cell := regexp.MustCompile("\x1b\\[38;5;(\\d+);48;5;(\\d+)m( |▀)")
	for _, margin := range []int{2, 4} {
		lines, width, err := Lines(text, margin)
		if err != nil || width != code.Size+2*margin || len(lines) != (width+1)/2 {
			t.Fatalf("margin %d: %d lines, width %d, %v", margin, len(lines), width, err)
		}
		for i, line := range lines {
			cells := cell.FindAllStringSubmatch(line, -1)
			if len(cells) != width || !strings.HasSuffix(line, reset) {
				t.Fatalf("line %d has %d squares: %q", i, len(cells), line)
			}
			for x, c := range cells {
				if c[3] == " " && c[1] != c[2] {
					t.Fatalf("line %d, square %d: a gap with two colors", i, x)
				}
				for half, color := range c[1:3] {
					y := 2*i + half - margin
					if (color == black) != code.Black(x-margin, y) || color != black && color != white {
						t.Fatalf("margin %d: square %d,%d has the color %s", margin, x-margin, y, color)
					}
				}
			}
		}
	}
}
