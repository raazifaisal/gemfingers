package secretfile

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The lines of an output keep their numbers, also behind a value of several lines.
func TestHiddenLinesKeepTheirNumbers(t *testing.T) {
	key := "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7\nq8f7Jk2mZx0Rt5Yp1Lc9Vb4Nn6Hj1Qm8Wx2sD\n-----END PRIVATE KEY-----"
	env := "A=1\nSIGNING_KEY=\"" + key + "\"\nWORDS=\"one two\nthree four\"\nLAST=5\n"
	v := project(t, map[string]string{".env": env})
	text := "first\n" + env + "end\n"
	hidden := v.Hide(text)
	if got, want := strings.Count(hidden, "\n"), strings.Count(text, "\n"); got != want {
		t.Errorf("%d line ends instead of %d:\n%s", got, want, hidden)
	}
	for _, bad := range []string{"MIIEvQ", "q8f7Jk", "one two", "three"} {
		if strings.Contains(hidden, bad) {
			t.Errorf("shows %q:\n%s", bad, hidden)
		}
	}
	lines := strings.Split(hidden, "\n")
	if lines[len(lines)-3] != "LAST=5" {
		t.Errorf("the lines moved: %q", lines)
	}
	for cut := range len(text) {
		first, rest := v.HideBytes([]byte(text), 0, cut), v.HideBytes([]byte(text), cut, len(text))
		if got, want := strings.Count(first, "\n")+strings.Count(rest, "\n"), strings.Count(text, "\n"); got != want {
			t.Fatalf("cut at %d gives %d line ends instead of %d", cut, got, want)
		}
	}
}

func TestALinkOutOfTheProjectIsNamed(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "shared")
	if err := os.WriteFile(outside, []byte("A_KEY="+linkValue+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v := project(t, map[string]string{"a.txt": "x\n"})
	var warned []string
	v.from.Warn = func(text string) { warned = append(warned, text) }
	if err := os.Symlink(outside, filepath.Join(v.workspace, ".env")); err != nil {
		t.Skip(err)
	}
	for range 3 {
		v.Refresh()
	}
	if len(warned) != 1 || !strings.Contains(warned[0], ".env (") {
		t.Errorf("warnings: %q", warned)
	}
	if err := os.Remove(filepath.Join(v.workspace, ".env")); err != nil {
		t.Fatal(err)
	}
	put(t, v.workspace, ".env", "A_KEY="+linkValue+"\n")
	v.Refresh()
	if strings.Contains(v.Hide(linkValue), linkValue) {
		t.Error("the file that took the place of the link was not read")
	}
}

// Many calls run at the same time, while a command rewrites the file. A value that
// was known once is hidden at every moment. Run with -race.
func TestCallsAtTheSameTime(t *testing.T) {
	const second = "q8f7Jk2mZx0Rt5Yp1Lc9Vb4N"
	v := project(t, map[string]string{".env": "A=" + linkValue + "\nB=" + second + "\n"})
	env := filepath.Join(v.workspace, ".env")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range 60 {
				if err := os.WriteFile(env, []byte([]string{"", "A=" + linkValue + "\n", "B=" + second + "\n"}[i%3]), 0o644); err != nil {
					t.Error(err)
				}
				v.Refresh()
			}
		})
		wg.Go(func() {
			for range 300 {
				note := v.Note("Tell the owner: " + linkValue + " was changed.")
				if got := v.Hide(linkValue + " " + second); strings.Contains(got, linkValue) || strings.Contains(got, second) {
					t.Errorf("shows %q", got)
				}
				if got := v.Net(note); got != note {
					t.Errorf("the note became %q", got)
				}
				view := v.View(env, "A="+linkValue+"\n")
				_, lost, err := v.Real(view, "A=1\n")
				if err == nil {
					_, err = v.Allow(view, lost)
				}
				if err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
}
