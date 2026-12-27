//go:build !darwin

package census

import "time"

// Available is false: the census needs the sandbox of macOS.
func Available() bool { return false }

// Name is what a program would carry.
type Name struct{}

func For(string) Name { return Name{} }

func (Name) CarriedBy(int) bool { return false }

func (Name) Carriers() ([]int, error) { return nil, ErrUnavailable }

func (Name) End(time.Duration) error { return ErrUnavailable }
