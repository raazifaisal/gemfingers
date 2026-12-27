//go:build !darwin

package runtime

// MaxProbeInput is the largest text that a probe takes.
const MaxProbeInput = 1 << 20

// Probe has no answer here: only the rules for the sandbox of macOS are tested.
func (rt *Runtime) Probe([]string, []byte) (output string, code int, ok bool) { return "", 0, false }
