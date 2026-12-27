// Package qr draws a QR code with the characters of a terminal.
package qr

import (
	"strings"

	"rsc.io/qr"
)

// Black and white have fixed numbers in the 256 colors, which no theme changes.
// A camera needs dark squares on a light ground, also in a dark terminal.
const (
	reset = "\x1b[0m"
	black = "16"
	white = "231"
)

// Lines returns the code for text, two rows of squares in each line. margin is
// the white border, in squares. All lines have the width that is returned.
func Lines(text string, margin int) (lines []string, width int, err error) {
	code, err := qr.Encode(text, qr.L)
	if err != nil {
		return nil, 0, err
	}
	color := func(x, y int) string {
		if code.Black(x, y) { // White outside of the code.
			return black
		}
		return white
	}
	for y := -margin; y < code.Size+margin; y += 2 {
		var line strings.Builder
		for x := -margin; x < code.Size+margin; x++ {
			top, bottom := color(x, y), color(x, y+1)
			line.WriteString("\x1b[38;5;" + top + ";48;5;" + bottom + "m")
			if top == bottom {
				line.WriteByte(' ') // Only the ground: letters can leave gaps between the lines.
			} else {
				line.WriteString("▀")
			}
		}
		lines = append(lines, line.String()+reset)
	}
	return lines, code.Size + 2*margin, nil
}
