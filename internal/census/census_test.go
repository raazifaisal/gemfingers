package census

import "testing"

// A number outside the range could mean a whole process group for the system.
func TestTheNumbersStartAgain(t *testing.T) {
	for _, test := range [][3]int{{500, 1, 501}, {99998, 1, 99999}, {99999, 1, 100}, {99990, 16, 106}} {
		if got := after(test[0], test[1]); got != test[2] {
			t.Errorf("%d after %d is %d, want %d", test[1], test[0], got, test[2])
		}
	}
}
