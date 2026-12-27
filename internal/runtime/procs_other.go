//go:build !darwin && !linux

package runtime

// hasProcList: commands are stopped through killProcess, and programs that a
// command leaves behind are not found.
const hasProcList = false

func listProcs() ([]proc, error) { return nil, nil }
func identify(int) identity      { return identity{} }
func programPath(int) string     { return "" }
func commandLine(int) string     { return "" }
func killPid(int)                {}

type guardian struct{}

func (*guardian) set(string) {}
func (*guardian) close()     {}
