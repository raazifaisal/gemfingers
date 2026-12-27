// Package usage adds up the call log: which tool takes the time, and which one
// fills the context. The console and the panel show the same table.
package usage

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"gemfingers/internal/i18n"
	"gemfingers/internal/runtime"
	"gemfingers/internal/tools"
)

const (
	// Time is how far back the table goes.
	Time       = 7 * 24 * time.Hour
	stepGap    = 3 * time.Second // Real Gemini: up to 3 s between calls of one step, 4 s and more between steps.
	ownersRest = 2 * time.Minute // A longer gap is a pause of the owner.
)

// Tool is the use of one tool.
type Tool struct {
	Name           string
	Calls, Failed  int
	Total, Longest time.Duration
	Bytes          int
}

// Table is the use of all tools, the largest size of the answers first.
type Table struct {
	Since           time.Time
	Calls, Steps    int
	Worked, Between time.Duration
	Tools           []Tool
	Bytes           int
}

// Count adds up the calls. It sorts them by their start.
func Count(calls []runtime.ClientCall) Table {
	if len(calls) == 0 {
		return Table{}
	}
	slices.SortFunc(calls, func(a, b runtime.ClientCall) int { return a.Start.Compare(b.Start) })
	table := Table{Since: calls[0].Start, Calls: len(calls)}
	table.Steps, table.Worked, table.Between = countSteps(calls)
	table.Tools, table.Bytes = useOfTools(calls)
	return table
}

// SinceText and StepsText are the lines above the table.
func (t Table) SinceText() string {
	return i18n.T("web.usage_since", map[string]any{"day": t.Since.Local().Format("2006-01-02")})
}

func (t Table) StepsText() string {
	return i18n.T("web.usage_steps", map[string]any{"calls": amount("call", t.Calls), "steps": amount("step", t.Steps), "worked": seconds(t.Worked), "between": seconds(t.Between)})
}

// amount is a number with its word, which is another one for 1.
func amount(word string, n int) string {
	if n != 1 {
		word += "s"
	}
	return i18n.T("web.n_"+word, map[string]any{"n": n})
}

// Cells are the texts of one row: the name, calls, failed calls, time in total,
// longest call, size of the answers, and share of the size.
func (t Table) Cells(use Tool) []string {
	return []string{use.Name, strconv.Itoa(use.Calls), strconv.Itoa(use.Failed), shortTime(use.Total), shortTime(use.Longest),
		shortSize(use.Bytes), fmt.Sprintf("%.1f%%", 100*float64(use.Bytes)/float64(max(t.Bytes, 1)))}
}

// useOfTools adds up the calls of each tool, the largest size first.
func useOfTools(calls []runtime.ClientCall) (uses []Tool, all int) {
	byName := map[string]Tool{}
	for _, call := range calls {
		name := call.Tool
		if !tools.IsTool(name) { // The client chooses the name.
			name = i18n.T("web.other_names", nil)
		}
		use, took := byName[name], call.End.Sub(call.Start)
		use.Name = name
		use.Calls++
		if call.Failed {
			use.Failed++
		}
		use.Total += took
		use.Longest = max(use.Longest, took)
		use.Bytes += call.Bytes
		all += call.Bytes
		byName[name] = use
	}
	return slices.SortedFunc(maps.Values(byName), func(a, b Tool) int {
		return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(a.Name, b.Name))
	}), all
}

// countSteps guesses the steps of Gemini from the gaps between calls, which are
// sorted by their start. The time of calls that ran at once counts one time.
func countSteps(calls []runtime.ClientCall) (steps int, worked, between time.Duration) {
	var end time.Time // The latest end so far.
	for i, call := range calls {
		gap := call.Start.Sub(end)
		if i == 0 || gap > stepGap {
			steps++
			if i > 0 && gap <= ownersRest {
				between += gap
			}
		}
		if i == 0 || gap > 0 {
			end = call.Start
		}
		if call.End.After(end) {
			worked += call.End.Sub(end)
			end = call.End
		}
	}
	return steps, worked, between
}

func seconds(d time.Duration) string { return fmt.Sprintf("%.1f", d.Seconds()) }

func shortTime(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%.1f ms", float64(d.Microseconds())/1000)
	}
	return seconds(d) + " s"
}

func shortSize(bytes int) string {
	if bytes < 1<<20 {
		return fmt.Sprintf("%.1f KB", float64(bytes)/(1<<10))
	}
	return fmt.Sprintf("%.1f MB", float64(bytes)/(1<<20))
}
