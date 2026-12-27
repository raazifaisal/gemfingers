package files

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/pathid"
	"gemfingers/internal/secretfile"
)

const (
	apiValue = "Zk3-Qm8_Wx2Rt7Yp5Lc9Vb4Nn6Hj1"
	envText  = "# settings\nPORT=3000\nAPI_KEY=\"" + apiValue + "\"\nDB_PASSWORD=prod\nCERT=\"line one\nline two\"\nLAST=x\n"
	pemText  = "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7\n-----END PRIVATE KEY-----\n"
)

// secretDir is a project whose checkpoint is number 7, or that has none.
func secretDir(t *testing.T, saved int, content map[string]string) string {
	t.Helper()
	dir := pathid.Canonical(t.TempDir())
	var names []string
	for name, text := range content {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if secretfile.FormatOf(name) != secretfile.None {
			names = append(names, name)
		}
	}
	secretfile.For(dir).SetSources(secretfile.Sources{Files: func() []string { return names }, Saved: func(string) int { return saved }})
	return dir
}

func TestReadFileShowsNoSecretValue(t *testing.T) {
	dir := secretDir(t, 7, map[string]string{".env": envText, "server.pem": pemText, "a.go": "package a\n\nconst key = \"" + apiValue + "\"\nconst Port = 3000\n", ".env.example": "API_KEY=put-your-key-here\n"})
	one := 1
	for name, want := range map[string]string{
		".env":         "Lines 1-6 of 6 from " + filepath.Join(dir, ".env") + "\n" + secretfile.Hint + "\n1: # settings\n2: PORT=[HIDDEN:PORT]\n3: API_KEY=\"[HIDDEN:API_KEY]\"\n4: DB_PASSWORD=[HIDDEN:DB_PASSWORD]\n5: CERT=\"[HIDDEN:CERT]\"\n6: LAST=[HIDDEN:LAST]",
		"server.pem":   "Lines 1-3 of 3 from " + filepath.Join(dir, "server.pem") + "\n" + secretfile.Hint + "\n1: -----BEGIN PRIVATE KEY-----\n2: [HIDDEN:private-key]\n3: -----END PRIVATE KEY-----",
		"a.go":         "Lines 1-4 of 4 from " + filepath.Join(dir, "a.go") + "\n" + secretfile.Hint + "\n1: package a\n2: \n3: const key = \"[HIDDEN:API_KEY]\"\n4: const Port = 3000",
		".env.example": "Lines 1-1 of 1 from " + filepath.Join(dir, ".env.example") + "\n1: API_KEY=put-your-key-here",
	} {
		got, err := ReadFile(dir, filepath.Join(dir, name), nil, nil, nil)
		if err != nil || got != want {
			t.Errorf("%s: %v\n got %q\nwant %q", name, err, got, want)
		}
	}
	// A line without a hidden value needs no explanation.
	if got, err := ReadFile(dir, filepath.Join(dir, "a.go"), &one, &one, nil); err != nil || got != "Lines 1-1 of 4 from "+filepath.Join(dir, "a.go")+"\n1: package a" {
		t.Errorf("one line: %q %v", got, err)
	}
	for offset := range 60 {
		if got, _ := ReadFile(dir, filepath.Join(dir, "a.go"), nil, nil, &offset); strings.Contains(got, apiValue[len(apiValue)-6:]) {
			t.Fatalf("ByteOffset %d shows the end of the value: %q", offset, got)
		}
	}
}

// Each of these would destroy a value of the owner, write a placeholder in its
// place, or put it where the next read_file shows it. Not one byte may change.
func TestWritesThatLoseOrShowAValueAreRefused(t *testing.T) {
	const allSame = "# settings\nPORT=[HIDDEN:PORT]\nAPI_KEY=\"[HIDDEN:API_KEY]\"\nDB_PASSWORD=[HIDDEN:DB_PASSWORD]\nCERT=\"[HIDDEN:CERT]\"\nLAST=[HIDDEN:LAST]\n"
	latin := "NAME=caf\xe9\nAPI_KEY=" + apiValue + "\n"
	content := map[string]string{
		".env": envText, "server.pem": pemText, "master.key": "0123456789abcdef0123456789abcdef", "a.go": "const key = \"" + apiValue + "\"\nvar x = 1\n",
		"plain.txt": "hello\n", ".env.latin": latin, "sa-secrets.yaml": "a:\n  token: |\n    one\n    two\nb: 5\n",
		"doc.md": "Write [HIDDEN:X] there.\n", "google-services.json": "{\"a\": {\"key\": \"one\"}, \"b\": 5}\n",
	}
	write := func(name, text string, mode string) func(string) (string, error) {
		return func(dir string) (string, error) {
			return WriteFile(dir, filepath.Join(dir, name), text, mode == "overwrite", mode == "append", noHook)
		}
	}
	edit := func(name, target, replacement string) func(string) (string, error) {
		return func(dir string) (string, error) {
			return EditFile(dir, filepath.Join(dir, name), target, replacement, true, noHook)
		}
	}
	for title, test := range map[string]struct {
		call func(dir string) (string, error)
		want string // in the error
	}{
		"overwrite without a value":              {write(".env", "PORT=1\n", "overwrite"), "lacks the hidden values"},
		"overwrite with one value missing":       {write(".env", strings.Replace(allSame, "LAST=[HIDDEN:LAST]\n", "", 1), "overwrite"), "[HIDDEN:LAST]"},
		"overwrite with a shorter placeholder":   {write(".env", strings.Replace(allSame, "[HIDDEN:API_KEY]", "[HIDDEN]", 1), "overwrite"), "stands for no value"},
		"overwrite with the word of the logs":    {write(".env", strings.Replace(allSame, "[HIDDEN:API_KEY]", "[REDACTED]", 1), "overwrite"), "stands for no value"},
		"overwrite with a placeholder too many":  {write(".env", allSame+"OLD=[HIDDEN:OLD]\n", "overwrite"), "stands for no value"},
		"overwrite with a value in a comment":    {write(".env", allSame+"# the password is [HIDDEN:DB_PASSWORD]\n", "overwrite"), "can be read"},
		"overwrite with other quotes":            {write(".env", strings.Replace(allSame, "\"[HIDDEN:CERT]\"", "'[HIDDEN:CERT]'", 1), "overwrite"), "quotes"},
		"overwrite of a key":                     {write("server.pem", "-----BEGIN PRIVATE KEY-----\nx\n-----END PRIVATE KEY-----\n", "overwrite"), "lacks"},
		"overwrite of source code with a value":  {write("a.go", "var x = 1\n", "overwrite"), "lacks"},
		"overwrite of a file in an old encoding": {write(".env.latin", "NAME=[HIDDEN:NAME]\nAPI_KEY=[HIDDEN:API_KEY]\n", "overwrite"), "UTF-8"},
		"overwrite of JSON":                      {write("google-services.json", "{}", "overwrite"), "lacks"},
		"a placeholder in a new file":            {write("b.go", "const key = \"[HIDDEN:API_KEY]\"\n", ""), "only in the file where you read it"},
		"a placeholder in a new secret file":     {write(".env.local", "API_KEY=[HIDDEN:API_KEY]\n", ""), "[HIDDEN:API_KEY]"},
		"a placeholder in an old file":           {write("plain.txt", "[HIDDEN:API_KEY]\n", "overwrite"), "only in the file where you read it"},
		"append of a placeholder":                {write(".env", "B=[HIDDEN:API_KEY]\n", "append"), "Append"},
		"append of a placeholder to a text":      {write("plain.txt", "[HIDDEN:API_KEY]\n", "append"), "Append"},
		"edit that moves a value to a comment":   {edit(".env", "DB_PASSWORD=[HIDDEN:DB_PASSWORD]", "# [HIDDEN:DB_PASSWORD]"), "can be read"},
		"edit that makes a section of a value":   {edit(".env", "PORT=[HIDDEN:PORT]", "[[HIDDEN:PORT]]"), "can be read"},
		"edit with a cut placeholder":            {edit(".env", "PORT=[HIDDEN:PORT]", "PORT=[HIDDEN:PO"), "stands for no value"},
		"edit with a value from another file":    {edit("a.go", "var x = 1", "var x = \"[HIDDEN:DB_PASSWORD]\""), "stands for no value"},
		"edit that guesses the start of a value": {edit(".env", "API_KEY=\""+apiValue[:4], "API_KEY=\""+apiValue[:4]), "not found"},
		"edit that guesses wrong":                {edit(".env", "API_KEY=\"xxxx", "API_KEY=\"xxxx"), "not found"},
		"edit of a word that is only in a value": {edit(".env", "prod", "dev"), "not found"},
	} {
		t.Run(title, func(t *testing.T) {
			dir := secretDir(t, 7, content)
			got, err := test.call(dir)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("result %q, error %v, not %q", got, err, test.want)
			}
			if err != nil && (strings.Contains(err.Error(), apiValue[:6]) || strings.Contains(err.Error(), "line one")) {
				t.Errorf("the error shows a value: %v", err)
			}
			list, _ := os.ReadDir(dir)
			if len(list) != len(content) {
				t.Errorf("there are %d files instead of %d", len(list), len(content))
			}
			for name, text := range content {
				if raw, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(raw) != text {
					t.Errorf("%s changed to %q %v", name, raw, err)
				}
			}
		})
	}
}

// These changes are odd, but no value gets lost and the next read shows none.
func TestOddWritesShowNoValue(t *testing.T) {
	for title, test := range map[string]struct {
		name, old string
		call      func(dir, path string) (string, error)
		values    []string
	}{
		"append that opens a key file": {"master.key", "0123456789abcdef0123456789abcdef", func(dir, path string) (string, error) {
			return WriteFile(dir, path, "-----BEGIN PUBLIC KEY-----\nx\n-----END PUBLIC KEY-----\n", false, true, noHook)
		}, []string{"0123456789abcdef"}},
		"append that breaks the JSON": {"google-services.json", "{\"a\": \"hunter\"}\n", func(dir, path string) (string, error) {
			return WriteFile(dir, path, "}\n", false, true, noHook)
		}, []string{"hunter"}},
		"append after an open quote": {".env", "A=\"hunter\nB=seven\n", func(dir, path string) (string, error) {
			return WriteFile(dir, path, "\"\n", false, true, noHook)
		}, []string{"hunter", "seven"}},
		"edit that puts text before a value": {".env", "PORT=3977\n", func(dir, path string) (string, error) {
			return EditFile(dir, path, "PORT=[HIDDEN:PORT]", "PORT=1 # [HIDDEN:PORT]\nx [HIDDEN:PORT] =", false, noHook)
		}, []string{"3977"}},
		"edit that opens the block of a value": {"my-secrets.yaml", "a:\n  token: |\n    hunter\n    seven\nb: 5\n", func(dir, path string) (string, error) {
			return EditFile(dir, path, "token: ", "token:\n    ", false, noHook)
		}, []string{"hunter", "seven"}},
		"a random value in a comment": {".env", "API_KEY=" + apiValue + "\n", func(dir, path string) (string, error) {
			return EditFile(dir, path, "API_KEY=[HIDDEN:API_KEY]", "# [HIDDEN:API_KEY]", false, noHook)
		}, []string{apiValue}},
	} {
		dir := secretDir(t, 7, map[string]string{test.name: test.old})
		path := filepath.Join(dir, test.name)
		_, err := test.call(dir, path)
		raw, _ := os.ReadFile(path)
		if err != nil && string(raw) != test.old {
			t.Errorf("%s: refused, and changed to %q", title, raw)
		}
		shown, _ := ReadFile(dir, path, nil, nil, nil)
		for _, value := range test.values {
			if !strings.Contains(string(raw), value) || strings.Contains(shown, value) {
				t.Errorf("%s (%v): %q\nis now %q\nand is shown as %q", title, err, value, raw, shown)
			}
		}
	}
}

func TestEditsAroundHiddenValues(t *testing.T) {
	forms := map[string]func(string) string{
		"LF":   func(s string) string { return s },
		"CRLF": func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") },
		"BOM":  func(s string) string { return string(bom) + s },
		"open": func(s string) string { return strings.TrimSuffix(s, "\n") },
	}
	for name, form := range forms {
		for _, test := range []struct{ target, replacement, old, now, note string }{
			{"PORT=[HIDDEN:PORT]", "PORT=4000", "PORT=3000", "PORT=4000", "The old value of [HIDDEN:PORT] is no longer in .env. Checkpoint 7 holds it."},
			{"# settings", "# settings\nNEW_FLAG=1", "# settings", "# settings\nNEW_FLAG=1", ""},
			{"DB_PASSWORD", "DATABASE_PASSWORD", "DB_PASSWORD", "DATABASE_PASSWORD", ""},
			{"PORT=[HIDDEN:PORT]\nAPI_KEY=\"[HIDDEN:API_KEY]\"\n", "API_KEY=\"[HIDDEN:API_KEY]\"\nPORT=[HIDDEN:PORT]\n", "PORT=3000\nAPI_KEY=\"" + apiValue + "\"\n", "API_KEY=\"" + apiValue + "\"\nPORT=3000\n", ""},
			{"CERT=\"[HIDDEN:CERT]\"\n", "", "CERT=\"line one\nline two\"\n", "", "Checkpoint 7"},
		} {
			dir := secretDir(t, 7, map[string]string{".env": form(envText)})
			path := filepath.Join(dir, ".env")
			got, err := EditFile(dir, path, test.target, test.replacement, false, noHook)
			raw, _ := os.ReadFile(path)
			want := form(strings.Replace(envText, test.old, test.now, 1))
			if err != nil || string(raw) != want || !strings.Contains(got, test.note) {
				t.Errorf("%s, %q: %q %v\n got %q\nwant %q", name, test.target, got, err, raw, want)
			}
		}
		// The whole view goes back with one new line.
		dir := secretDir(t, 7, map[string]string{".env": form(envText)})
		path := filepath.Join(dir, ".env")
		view := secretfile.For(dir).View(path, form(envText)).Text
		if got, err := WriteFile(dir, path, view, true, false, noHook); err != nil || !strings.HasPrefix(got, "No change") {
			t.Errorf("%s: the same view gives %q %v", name, got, err)
		}
		if _, err := WriteFile(dir, path, view+"\nNEW=1\n", true, false, noHook); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if raw, _ := os.ReadFile(path); string(raw) != form(envText)+"\nNEW=1\n" {
			t.Errorf("%s: overwrite gives %q", name, raw)
		}
		if _, err := WriteFile(dir, path, "MORE=2\n", false, true, noHook); err != nil {
			t.Errorf("%s: append: %v", name, err)
		}
		if raw, _ := os.ReadFile(path); !strings.HasPrefix(string(raw), form(envText)) || !strings.HasSuffix(strings.TrimRight(string(raw), "\r\n"), "MORE=2") {
			t.Errorf("%s: append gives %q", name, raw)
		}
	}
}

func TestAValueWithoutACheckpointStays(t *testing.T) {
	dir := secretDir(t, 0, map[string]string{".env": envText})
	path := filepath.Join(dir, ".env")
	if got, err := EditFile(dir, path, "PORT=[HIDDEN:PORT]", "PORT=1", false, noHook); err == nil || !strings.Contains(err.Error(), "no checkpoint holds this file") {
		t.Errorf("%q %v", got, err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != envText {
		t.Errorf("the file changed: %q", raw)
	}
	if _, err := EditFile(dir, path, "# settings", "# my settings", false, noHook); err != nil {
		t.Errorf("an edit that keeps all values: %v", err)
	}
}

// A document about the placeholders is an ordinary file.
func TestTextAboutPlaceholdersCanBeEdited(t *testing.T) {
	dir := secretDir(t, 0, map[string]string{".env": envText, "doc.md": "Write [HIDDEN:X] there.\n"})
	path := filepath.Join(dir, "doc.md")
	if _, err := EditFile(dir, path, "Write [HIDDEN:X]", "Put [HIDDEN:X]", false, noHook); err != nil {
		t.Error(err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != "Put [HIDDEN:X] there.\n" {
		t.Errorf("%q", raw)
	}
}

// New text in UTF-8 at the end of a file in UTF-16 makes all of it unreadable.
func TestAppendLeavesOtherEncodingsAlone(t *testing.T) {
	wide := func(mark string) string {
		return mark + strings.Join(strings.Split("PORT=3000\n", ""), "\x00") + "\x00"
	}
	for name, old := range map[string]string{
		".env": wide("\xff\xfe"), "a.txt": wide("\xff\xfe"), "b.txt": wide("\xfe\xff\x00"), "c.txt": wide(""), "d.txt": "\xff\xfe",
	} {
		dir := secretDir(t, 7, map[string]string{name: old})
		path := filepath.Join(dir, name)
		if got, err := WriteFile(dir, path, "NEW=1\n", false, true, noHook); err == nil || !strings.Contains(err.Error(), "is not valid UTF-8") {
			t.Errorf("%s: %q %v", name, got, err)
		}
		if raw, _ := os.ReadFile(path); string(raw) != old {
			t.Errorf("%s changed to %q", name, raw)
		}
	}
}
