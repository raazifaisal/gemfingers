package runtime

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// Step is one tool call of a client, for the owner who watches. End is zero while it
// runs. Steps are only in memory.
type Step struct {
	Start, End time.Time
	Tool, Text string
	Failed     bool
	why        string // What Gemini says about it, in its own words.
	exact      string // The command, to find the step of a request.
}

// Brief tells the owner what a request is for. Both parts are the words of Gemini, so a
// page must say that, and must show the command itself too.
type Brief struct {
	Why    string
	Before []string // The last steps before it, the oldest one first.
}

const (
	mostSteps    = 30
	longestAbout = 4 << 10 // A command can be long, and the owner sees one line.
	stepsBefore  = 3
)

// BeginStep notes that a call begins. text is the call in a few words, why is what
// Gemini says about it, and command is the whole command. end is for its end.
func (rt *Runtime) BeginStep(tool, text, why, command string) (end func(failed bool)) {
	step := &Step{Start: time.Now(), Tool: clip(tool, 100), Text: clip(text, longestAbout), why: clip(why, longestAbout), exact: command}
	rt.stepsMu.Lock()
	defer rt.stepsMu.Unlock()
	rt.steps = append(rt.steps, step)
	if len(rt.steps) > mostSteps {
		rt.steps = slices.Clone(rt.steps[len(rt.steps)-mostSteps:])
	}
	return func(failed bool) {
		rt.stepsMu.Lock()
		defer rt.stepsMu.Unlock()
		step.End, step.Failed = time.Now(), failed
	}
}

// Steps are the last calls, the newest one first.
func (rt *Runtime) Steps() []Step {
	rt.stepsMu.Lock()
	defer rt.stepsMu.Unlock()
	list := make([]Step, 0, len(rt.steps))
	for _, step := range slices.Backward(rt.steps) {
		list = append(list, *step)
	}
	return list
}

// briefFor finds what Gemini said about a request that comes up now. When several calls run
// and none is this command, it is not clear which one asks, so there is no Why.
func (rt *Runtime) briefFor(text string) (b Brief) {
	rt.stepsMu.Lock()
	defer rt.stepsMu.Unlock()
	var asks *Step
	running := 0
	for _, step := range slices.Backward(rt.steps) {
		if !step.End.IsZero() {
			if len(b.Before) < stepsBefore {
				b.Before = append(b.Before, cmp.Or(step.why, step.Text, step.Tool))
			}
			continue
		}
		if running++; step.exact != "" && strings.TrimSpace(step.exact) == strings.TrimSpace(text) {
			b.Why = step.why
		}
		asks = step
	}
	if running == 1 && asks.exact == "" { // A script in the background can ask during another command.
		b.Why = asks.why
	}
	slices.Reverse(b.Before)
	return b
}

// Brief is what the pages show with a request: without secrets, and each part in one line.
func (rt *Runtime) Brief(item Approval) Brief {
	line := func(text string) string { return clip(strings.Join(strings.Fields(rt.ForLog(text)), " "), 200) }
	b := Brief{Why: line(item.brief.Why)}
	for _, step := range item.brief.Before {
		b.Before = append(b.Before, line(step))
	}
	return b
}
