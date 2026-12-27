// Package touch asks the owner for a finger on the Touch ID key of this Mac, or for the
// password of his account. macOS shows the question, so no program can press the button
// for him.
package touch

import (
	"context"
	"errors"
	"strings"
	"time"
)

// AskTime is the longest time that Ask needs.
const AskTime = time.Minute

var (
	// ErrNo means that he cancelled, that the finger was a wrong one, or that he did not
	// answer in time.
	ErrNo = errors.New("the owner did not confirm")
	// ErrUnable means that macOS cannot show the question now.
	ErrUnable = errors.New("no Touch ID question is possible")
)

// result reads what the script says: "yes", or "no" and the code of macOS. All else is no yes.
func result(said string, err error) error {
	if err != nil {
		return ErrUnable
	}
	switch said = strings.TrimSpace(said); said {
	case "yes":
		return nil
	case "no -1", "no -2", "no -3", "no -4", "no -9", "no late": // Wrong finger, or cancelled in one of the ways.
		return ErrNo
	}
	return ErrUnable
}

// Ask returns nil when the owner has confirmed. why comes after "is trying to" in the
// question of macOS.
func Ask(ctx context.Context, why string) error {
	ctx, cancel := context.WithTimeout(ctx, AskTime)
	defer cancel()
	return ask(ctx, why)
}
