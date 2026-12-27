//go:build !darwin

package touch

import "context"

// Works says whether this system has such a question at all.
const Works = false

func ask(context.Context, string) error { return ErrUnable }
