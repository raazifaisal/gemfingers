package touch

import (
	"errors"
	"testing"
)

func TestOnlyAYesIsAYes(t *testing.T) {
	broken := errors.New("exit status 1")
	for _, one := range []struct {
		said string
		err  error
		want error
	}{
		{"yes\n", nil, nil}, {"yes", broken, ErrUnable}, {"", nil, ErrUnable}, {"yes no", nil, ErrUnable},
		{"no -2\n", nil, ErrNo}, {"no -1", nil, ErrNo}, {"no late", nil, ErrNo}, {"no -1004", nil, ErrUnable}, {"no 0", nil, ErrUnable},
	} {
		if got := result(one.said, one.err); got != one.want {
			t.Errorf("%q, %v: %v, want %v", one.said, one.err, got, one.want)
		}
	}
}
