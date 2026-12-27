//go:build !darwin

package checkpoint

import (
	"errors"
	"io/fs"
	"os"
)

func clone(int, string, int, string) error { return errors.ErrUnsupported }

func thaw(*os.Root, string, fs.FileInfo) {}
