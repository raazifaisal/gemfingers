// Package version holds the gemfingers binary version string.
// Release builds override Version with -X.
package version

// Version is the binary version. CI sets it from the git ref.
var Version = "0.1.13"
