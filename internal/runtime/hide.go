package runtime

// HideFunc returns the part from:to of b without secret values. It looks at all
// of b, so that a value which the edge of the part cuts is hidden too. The number
// of line ends must stay the same.
type HideFunc func(b []byte, from, to int) string

// SetHide registers the filter for secret values. Nil shows everything.
func (rt *Runtime) SetHide(hide HideFunc) { rt.hide.Store(&hide) }

// hidePart is the one way to cut text that a command or a file wrote: first
// hide, then cut. A cut before that can leave half of a password, and nothing
// recognizes a half. The server's own sentences do not go through it.
func (rt *Runtime) hidePart(b []byte, from, to int) string {
	if hide := rt.hide.Load(); hide != nil && *hide != nil {
		return (*hide)(b, from, to)
	}
	return string(b[from:to])
}

// HidePart is hidePart for other packages.
func (rt *Runtime) HidePart(b []byte, from, to int) string { return rt.hidePart(b, from, to) }
