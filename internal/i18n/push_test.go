package i18n

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A name that is missing in one language would show as {name} to the owner, or hide
// what a push does.
func TestPushTextsNameTheSameInBothLanguages(t *testing.T) {
	names := regexp.MustCompile(`\{[a-z]+\}`)
	in := func(text string) []string {
		found := names.FindAllString(text, -1)
		slices.Sort(found)
		return slices.Compact(found)
	}
	count := 0
	for key, en := range enTable {
		if !strings.HasPrefix(key, "push.") {
			continue
		}
		count++
		zh, ok := zhTable[key]
		if !ok || zh == "" || en == "" {
			t.Errorf("%s is missing in one language", key)
		}
		if !slices.Equal(in(en), in(zh)) {
			t.Errorf("%s: %v and %v", key, in(en), in(zh))
		}
	}
	for key := range zhTable {
		if _, ok := enTable[key]; !ok && strings.HasPrefix(key, "push.") {
			t.Errorf("%s is only in Chinese", key)
		}
	}
	if count < 10 {
		t.Errorf("only %d texts", count)
	}
	// The owner copies the command from there, so nothing may stick to its end.
	for language, table := range map[string]map[string]string{"en": enTable, "zh": zhTable} {
		if !strings.HasSuffix(table["push.address"], " gemfingers push remove {address}") {
			t.Errorf("%s: %s", language, table["push.address"])
		}
	}
}
