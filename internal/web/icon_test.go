package web

import (
	"bytes"
	"encoding/xml"
	"image/png"
	"strings"
	"testing"
)

func TestTheIconFilesAreGood(t *testing.T) {
	for size, data := range map[int][]byte{512: iconPNG, 64: faviconPNG} {
		picture, err := png.Decode(bytes.NewReader(data))
		if err != nil || picture.Bounds().Dx() != size || picture.Bounds().Dy() != size {
			t.Fatalf("%d: %v", size, err)
		}
		if _, _, _, corner := picture.At(0, 0).RGBA(); corner != 0 {
			t.Errorf("%d: the corner is not transparent", size)
		}
		if _, _, _, middle := picture.At(size/2, size/2).RGBA(); middle != 0xffff {
			t.Errorf("%d: the middle is transparent", size)
		}
	}
	if err := xml.Unmarshal([]byte(iconSVG), new(struct{})); err != nil || strings.Contains(iconSVG, "<script") {
		t.Fatalf("icon.svg: %v", err)
	}
	// Gemini gets the SVG at each connection, so it stays small.
	if len(SVGDataURI()) > 3000 {
		t.Errorf("the icon in the connection data has %d characters", len(SVGDataURI()))
	}
}
