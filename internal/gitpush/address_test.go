package gitpush

import (
	"strings"
	"testing"
)

func TestFinalAppliesTheRulesOfTheOwnerAsGitDoes(t *testing.T) {
	rule := func(base, kind, from string) setting { return setting{"url." + base + "." + kind, from} }
	const in, push = "insteadof", "pushinsteadof"
	for _, tc := range []struct {
		name  string
		raw   string
		isURL bool
		rules []setting
		want  Address // Empty: refused.
	}{
		{"no rule", "https://github.com/alice/demo.git", false, nil, "https://github.com/alice/demo.git"},
		{"nothing is cut or added", "https://github.com/alice/demo", true, nil, "https://github.com/alice/demo"},
		{"a short name", "gh:alice/demo.git", false, []setting{rule("https://github.com/", in, "gh:")}, "https://github.com/alice/demo.git"},
		{"ssh becomes https", "git@github.com:alice/demo.git", false, []setting{rule("https://github.com/", in, "git@github.com:")}, "https://github.com/alice/demo.git"},
		{"the longest start wins", "gh:alice/demo", false, []setting{rule("https://a.com/", in, "gh:"), rule("https://b.com/", in, "gh:alice/"), rule("https://c.com/", in, "gh:r")}, "https://b.com/demo"},
		{"the first of two equal ones wins", "gh:demo", false, []setting{rule("https://a.com/", in, "gh:"), rule("https://b.com/", in, "gh:")}, "https://a.com/demo"},
		{"one that does not fit", "https://github.com/a/b", false, []setting{rule("https://x.com/", in, "https://gitlab.com/")}, "https://github.com/a/b"},
		{"the base keeps its letters", "gh:b", false, []setting{rule("https://github.com/Alice.insteadOf/", in, "gh:")}, "https://github.com/Alice.insteadOf/b"},
		{"for a push, pushInsteadOf counts first", "gh:a/b", false, []setting{rule("https://read.com/", in, "gh:a/"), rule("https://write.com/", push, "gh:")}, "https://write.com/a/b"},
		{"without a fitting pushInsteadOf, insteadOf counts", "gh:a/b", false, []setting{rule("https://write.com/", push, "gl:"), rule("https://read.com/", in, "gh:")}, "https://read.com/a/b"},
		{"with a pushurl, pushInsteadOf does not count", "gh:a/b", true, []setting{rule("https://write.com/", push, "gh:"), rule("https://read.com/", in, "gh:")}, "https://read.com/a/b"},
		{"with a pushurl and only pushInsteadOf", "https://github.com/a/b", true, []setting{rule("https://write.com/", push, "https://github.com/")}, "https://github.com/a/b"},
		{"not applied twice", "one:x", false, []setting{rule("https://two.com/", in, "one:"), rule("https://three.com/", in, "https://two.com/")}, "https://two.com/x"},
		{"not applied after pushInsteadOf", "one:x", false, []setting{rule("https://two.com/", push, "one:"), rule("https://three.com/", in, "https://two.com/")}, "https://two.com/x"},
		{"a rule that leads to ssh", "https://github.com/a/b", false, []setting{rule("git@github.com:", in, "https://github.com/")}, ""},
		{"a push rule that leads to ssh", "https://github.com/a/b", false, []setting{rule("ssh://git@github.com/", push, "https://github.com/")}, ""},
		{"a rule that leads to http", "https://github.com/a/b", false, []setting{rule("http://github.com/", in, "https://github.com/")}, ""},
		{"other settings", "https://github.com/a/b", false, []setting{{"credential.helper", "https://"}, {"credential.https://github.com.helper", "https://github.com"}, {"url.insteadof", "https://"}, {"insteadof", "https://"}}, "https://github.com/a/b"},
	} {
		got, err := final(tc.raw, tc.isURL, tc.rules)
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%s: %q, %v", tc.name, got, err)
		}
	}
}

func TestFinalTakesOnlyPlainHTTPS(t *testing.T) {
	long := "https://github.com/" + strings.Repeat("a", 200)
	good := []string{"https://github.com/a/b.git", "https://git.example-1.org/~me/x_y/z-1", "https://192.168.1.2/a", "https://xn--e1awd7f.com/a", "https://github.com/a/.github", long[:200]}
	bad := []string{
		"", "https://", "https:///a", "https://github.com", "https://github.com/", "https://github.com//a", "https://github.com/a//b", "https://github.com/a/", "https://github.com/a/./b", "https://github.com/a/..", "https://github.com/../b",
		"http://github.com/a/b", "HTTPS://github.com/a/b", "https:/github.com/a", "git://github.com/a/b", "ftp://github.com/a/b", "file:///tmp/a", "/tmp/a", "../a", "a", "ext::sh -c x", "https::https://github.com/a",
		"git@github.com:a/b.git", "ssh://git@github.com/a/b.git", "github.com:a/b",
		"https://GitHub.com/a/b", "https://localhost/a", "https://github.com:443/a", "https://github.com:/a", "https://github.com./a", "https://.github.com/a", "https://a..com/b", "https://[::1]/a", "https://-a.com/b", "https://a.com-/b",
		"https://user@github.com/a", "https://user:pw@github.com/a", "https://@github.com/a", "https://github.com@evil.com/a", "https://github.com\\@evil.com/a",
		"https://github.com/a?b=c", "https://github.com/a#b", "https://github.com/a%2fb", "https://github.com/a b", "https://github.com/a:b", "https://github.com/a@b", "https://github.com/a+b", "https://github.com/a\\b",
		"https://github.com/a\n", "https://github.com/a\nb", "\nhttps://github.com/a", " https://github.com/a", "https://github.com/a\x00", "https://github.com/\x1b[2J", "https://github.com\n.evil.com/a",
		"https://githüb.com/a", "https://gіthub.com/a", "https://github.com/ü", "https://github.com/а", "https://github.com/a\u202eb", "https://github.com/a\u200bb", "https://github。com/a", // The і and the а are Cyrillic.
		long[:201],
	}
	for _, raw := range good {
		if got, err := final(raw, false, nil); string(got) != raw || err != nil {
			t.Errorf("%q: %q, %v", raw, got, err)
		}
	}
	for _, raw := range bad {
		if got, err := final(raw, false, nil); got != "" || err == nil {
			t.Errorf("%q was taken: %q", raw, got)
		}
	}

	defer func() { local = "" }()
	local = "http://127.0.0.1:1234/"
	for raw, want := range map[string]bool{"http://127.0.0.1:1234/demo.git": true, "https://github.com/a": true, "http://127.0.0.1:12345/demo.git": false, "http://127.0.0.1/demo.git": false} {
		if _, err := final(raw, false, nil); (err == nil) != want {
			t.Errorf("for a test, %q: %v", raw, err)
		}
	}
}

// An address can hold a login: that of the project, or one from the settings of the owner.
func TestTheReasonForNoPushIsClearAndRepeatsNoAddress(t *testing.T) {
	const set = "git remote set-url"
	for _, tc := range []struct{ raw, base, from, want, not string }{
		{raw: "git@github.com:alice/demo.git", want: "only to https addresses"},
		{raw: "git@github.com:alice/demo.git", want: set},
		{raw: "ssh://git:hunter2@github.com/alice/demo.git", want: "ssh"},
		{raw: "https://alice:hunter2@github.com/alice/demo.git", want: "user or a password"},
		{raw: "https://alice:hun/ter2@github.com/alice/demo.git", want: set},
		{raw: "https://hunter2@github.com/alice/demo.git", want: set},
		{raw: "http://alice:hunter2@github.com/alice/demo.git", want: set},
		{raw: "https://github.com:hunter2/alice/demo.git", want: set},
		{raw: "https://github.com/alice/demo.git?hunter2", want: set},
		{raw: "https://github.com/alice/demo", base: "https://hunter2@github.com/", from: "https://github.com/", want: "settings of the owner", not: set},
		{raw: "https://github.com/alice/demo", base: "git@github.com:", from: "https://github.com/", want: "settings of the owner", not: set},
	} {
		var rules []setting
		if tc.base != "" {
			rules = []setting{{"url." + tc.base + ".insteadof", tc.from}}
		}
		_, err := final(tc.raw, false, rules)
		if err == nil {
			t.Errorf("%q was taken", tc.raw)
			continue
		}
		text := err.Error()
		if !strings.Contains(text, tc.want) || tc.not != "" && strings.Contains(text, tc.not) || len(text) > 300 {
			t.Errorf("%q: %s", tc.raw, text)
		}
		for _, part := range []string{"hunter2", "ter2", "alice", "demo"} {
			if strings.Contains(text, part) {
				t.Errorf("%q is in the text: %s", part, text)
			}
		}
	}
}
