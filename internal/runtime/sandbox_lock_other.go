//go:build !unix

package runtime

import (
	"errors"
	"os"
)

// lockFile is not needed where commands have no sandbox.
func lockFile(string, bool) (*os.File, error) { return nil, errors.ErrUnsupported }
