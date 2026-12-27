package web

import (
	_ "embed"
	"encoding/base64"
)

// The icon is a hand with a cut gem as its palm. favicon.png is a simpler
// drawing of it, because the gaps in the gem blur at the size of a browser tab.
var (
	//go:embed icon.svg
	iconSVG string
	//go:embed icon.png
	iconPNG []byte
	//go:embed favicon.png
	faviconPNG []byte
)

// PNG returns the icon with 512 x 512 pixels.
func PNG() []byte { return iconPNG }

// SVGDataURI returns a base64 data URI for the SVG server icon.
func SVGDataURI() string {
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(iconSVG))
}
