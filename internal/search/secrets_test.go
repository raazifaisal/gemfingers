package search

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/pathid"
	"gemfingers/internal/secretfile"
)

const secretValue = "Zk3-Qm8_Wx2Rt7Yp5Lc9Vb4Nn6Hj1"

func secretDir(t *testing.T, content map[string]string) string {
	t.Helper()
	dir := pathid.Canonical(t.TempDir())
	for name, text := range content {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	secretfile.For(dir).SetSources(secretfile.Sources{Files: func() []string { return []string{".env"} }})
	return dir
}

func TestGrepShowsNoSecretValue(t *testing.T) {
	dir := secretDir(t, map[string]string{
		".env":       "PORT=3000\r\nAPI_KEY=" + secretValue + "\r\nCERT=\"one\r\ntwo\"\r\nLAST=prod\r\n",
		"server.pem": "-----BEGIN PRIVATE KEY-----\nabc1\nabc2\nabc3\n-----END PRIVATE KEY-----\nafter\n",
		"a.txt":      "x\n" + strings.Repeat("y", 235) + " " + secretValue + "\nLAST=prod is not PORT=3000\nplain prod\n",
	})
	for _, test := range []struct {
		query string
		regex bool
		want  []string // The hits, without the folder.
	}{
		{"API_KEY", false, []string{".env:2:API_KEY=[HIDDEN:API_KEY]"}},
		{"3000", false, []string{".env:1:PORT=[HIDDEN:PORT]", "a.txt:3:LAST=prod is not PORT=3000"}},
		{"two|LAST", true, []string{".env:3:[HIDDEN:CERT]\"", ".env:4:LAST=[HIDDEN:LAST]", "a.txt:3:LAST=prod is not PORT=3000"}},
		{"abc|after", true, []string{"server.pem:2:[HIDDEN:private-key]", "server.pem:4:after"}},
		{secretValue[:8], false, []string{".env:2:API_KEY=[HIDDEN:API_KEY]", "a.txt:2:" + strings.Repeat("y", 235) + " [HID"}},
		{"plain", false, []string{"a.txt:4:plain prod"}},
	} {
		got, err := GrepSearch(dir, dir, test.query, false, test.regex, anyPath)
		if err != nil {
			t.Fatal(err)
		}
		head, hits, _ := strings.Cut(strings.ReplaceAll(got, dir+string(filepath.Separator), ""), "\n")
		if hits != strings.Join(test.want, "\n") {
			t.Errorf("%s (%s)\n got %q\nwant %q", test.query, head, hits, test.want)
		}
	}
}

// Every line that the search sees has its place in the view.
func TestEachLineHasItsView(t *testing.T) {
	values := secretfile.For(t.TempDir())
	for _, text := range []string{"", "a", "a\n", "\n", "\n\n", "a\r\nb", "a\rb\r\n\r\n", "A=\"x\ny\nz\"\nB=1", "A=\"x\ny\nz\"", "A=\"x\r\ny\r\n\r\nz\"\r\n", "A=1\n\n\nB=\"\n\""} {
		lines, numbers := values.View("/x/.env", text).Lines()
		if want := len(splitKeep(text)); len(lines) != want || len(numbers) != want {
			t.Errorf("%q has %d lines, and the view %d", text, want, len(lines))
		}
	}
}

func TestOutlineShowsNoSecretValue(t *testing.T) {
	dir := secretDir(t, map[string]string{
		".env": "API_KEY=" + secretValue + "\n",
		"a.js": "export function pay(link = \"" + secretValue + "\") {}\n",
		"b.md": "# Pay with " + secretValue + "\n",
		"c.py": "def pay(link=\"" + secretValue + "\"):\n    pass\n",
	})
	got, err := CodeOutline(dir, dir, OutlineOptions{}, anyPath)
	if err != nil || strings.Count(got, "[HIDDEN:API_KEY]") != 3 || strings.Contains(got, secretValue[:6]) {
		t.Errorf("%v\n%s", err, got)
	}
}
