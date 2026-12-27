package i18n

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// template is an English reason with its key, such as "{name} rewrites disks".
type template struct {
	key   string
	text  *regexp.Regexp
	names []string
}

var placeholder = regexp.MustCompile(`\\\{(\w+)\\\}`) // After QuoteMeta.

// templates are the reasons in the tables, the longest one first.
var templates = sync.OnceValue(func() (list []template) {
	for key, text := range enTable {
		if !strings.HasPrefix(key, "reason.") {
			continue
		}
		t := template{key: key}
		quoted := regexp.QuoteMeta(text)
		for _, found := range placeholder.FindAllStringSubmatch(quoted, -1) {
			t.names = append(t.names, found[1])
		}
		t.text = regexp.MustCompile("(?s)^" + placeholder.ReplaceAllLiteralString(quoted, "(.+)") + "$")
		list = append(list, t)
	}
	slices.SortFunc(list, func(a, b template) int {
		return cmp.Or(len(enTable[b.key])-len(enTable[a.key]), strings.Compare(a.key, b.key))
	})
	return list
})

// Reason is why the owner is asked, in his language. The server keeps the English text,
// which Gemini reads too, and which says what an approval is for. So this is only for what
// the owner sees. A reason that is not in the tables stays as it is.
func Reason(text string) string {
	if current == "en" {
		return text
	}
	const and = ", and " // Two reasons in one question.
	for at := 0; ; {
		i := strings.Index(text[at:], and)
		if i < 0 {
			if out, ok := reason(text); ok {
				return out
			}
			return text
		}
		first, ok := reason(text[:at+i])
		second, also := reason(text[at+i+len(and):])
		if ok && also {
			return first + T("reasons.and", nil) + second
		}
		at += i + len(and)
	}
}

func reason(text string) (string, bool) {
	for _, t := range templates() {
		found := t.text.FindStringSubmatch(text)
		if found == nil {
			continue
		}
		var pairs []string
		for i, name := range t.names {
			value := found[i+1]
			if inner, ok := reason(value); ok { // Such as "the whole project folder".
				value = inner
			}
			pairs = append(pairs, "{"+name+"}", value)
		}
		return strings.NewReplacer(pairs...).Replace(T(t.key, nil)), true
	}
	return "", false
}
