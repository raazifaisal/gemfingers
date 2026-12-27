//go:build !darwin

package runtime

// secondName is only for the sandbox of macOS. Other systems refuse such roles.
func (rt *Runtime) secondName(*RoleLimits) error { return errNoPlaces }
