//go:build !darwin

package files

import (
	"errors"
	"os"
)

func cloneFile(*os.File, *os.Root, string) error { return errors.ErrUnsupported }

func mayReplace(*os.Root, string) (bool, error) { return true, nil }

func aclNote(*os.File) string { return "" }
