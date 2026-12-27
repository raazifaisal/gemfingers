package runtime

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"gemfingers/internal/config"
	"gemfingers/internal/toolerr"
)

const (
	maxPlanSteps    = 25
	maxPlanFindings = 25
	maxPlanRunes    = 300
	maxNoteBytes    = 2 << 10
	// maxPlanBytes keeps the plan small enough for the answer of workspace_context.
	maxPlanBytes = 12 << 10
)

// PlanStep is one tracked step in the checklist.
type PlanStep struct {
	Title  string `json:"Title"`
	Status string `json:"Status"`
	Note   string `json:"Note,omitempty"`
}

// Plan is the plan of the work in this workspace, and the note for the next chat.
// Both are in one file in the data folder, which commands and file tools cannot
// reach. Nothing is kept in memory, so two servers for one workspace agree.
type Plan struct {
	Goal     string     `json:"goal,omitempty"`
	Steps    []PlanStep `json:"steps,omitempty"`
	Findings []string   `json:"findings,omitempty"`
	Updated  time.Time  `json:"updated,omitzero"`

	Note        string    `json:"note,omitempty"`
	NoteUpdated time.Time `json:"noteUpdated,omitzero"`
}

var validPlanStatuses = map[string]struct{}{
	"pending": {}, "in_progress": {}, "done": {}, "skipped": {}, "failed": {},
}

// HasSteps reports whether there is a plan, and not only a note.
func (p Plan) HasSteps() bool { return p.Goal != "" || len(p.Steps) > 0 || len(p.Findings) > 0 }

func (rt *Runtime) planFile() string { return config.WorkspaceData("plan", rt.Workspace) + ".json" }

// planLocked reads the file. Without one, and with a damaged one, the plan is empty.
func (rt *Runtime) planLocked() (p Plan, err error) {
	raw, err := os.ReadFile(rt.planFile())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Plan{}, nil
	case err != nil:
		return Plan{}, toolerr.Newf("The plan could not be read: %s", err)
	case json.Unmarshal(raw, &p) != nil:
		return Plan{}, nil
	}
	return p, nil
}

// PlanSet replaces the plan, the note, or both. The one that a call leaves out
// stays as it was. The disk is written only when something changed.
func (rt *Runtime) PlanSet(goal string, steps []PlanStep, findings []string, note string) (Plan, error) {
	next, err := newPlan(goal, steps, findings, note)
	if err != nil {
		return Plan{}, err
	}
	// The file stays for a long time, and after a change of .env no filter knows the
	// old value. ForLog would be too much here: it takes normal words out of a note.
	next = eachText(next, rt.values().Net)
	rt.planMu.Lock()
	defer rt.planMu.Unlock()
	old, err := rt.planLocked()
	if err != nil {
		return Plan{}, err
	}
	now := wallClock().UTC()
	next.Updated, next.NoteUpdated = now, now
	if !next.HasSteps() || samePlan(next, old) {
		next.Goal, next.Steps, next.Findings, next.Updated = old.Goal, old.Steps, old.Findings, old.Updated
	}
	if next.Note == "" || next.Note == old.Note {
		next.Note, next.NoteUpdated = old.Note, old.NoteUpdated
	}
	if next.Updated.Equal(old.Updated) && next.NoteUpdated.Equal(old.NoteUpdated) {
		return old, nil
	}
	raw := encodePlan(next)
	if len(raw) > maxPlanBytes {
		return Plan{}, toolerr.Newf("Plan and note have %d bytes, and at most %d are possible. Shorten the steps and findings. Nothing was changed.", len(raw), maxPlanBytes)
	}
	if err := writePrivate(rt.planFile(), raw); err != nil {
		return Plan{}, toolerr.Newf("The plan could not be saved, so nothing was changed: %s", err)
	}
	return next, nil
}

func newPlan(goal string, steps []PlanStep, findings []string, note string) (Plan, error) {
	if len(steps) > maxPlanSteps {
		return Plan{}, toolerr.Newf("plan has %d steps (max %d)", len(steps), maxPlanSteps)
	}
	if len(findings) > maxPlanFindings {
		return Plan{}, toolerr.Newf("plan has %d findings (max %d)", len(findings), maxPlanFindings)
	}
	next := Plan{Goal: clipPlanText(strings.TrimSpace(goal), maxPlanRunes), Note: strings.TrimSpace(note)}
	if len(next.Note) > maxNoteBytes {
		return Plan{}, toolerr.Newf("The note has %d bytes, and at most %d are possible. Shorten it. Nothing was changed.", len(next.Note), maxNoteBytes)
	}
	for _, st := range steps {
		title := clipPlanText(strings.TrimSpace(st.Title), maxPlanRunes)
		if title == "" {
			return Plan{}, toolerr.New("each plan step requires a non-empty Title")
		}
		status := strings.ToLower(strings.TrimSpace(st.Status))
		if status == "" {
			status = "pending"
		}
		if _, ok := validPlanStatuses[status]; !ok {
			return Plan{}, toolerr.Newf("invalid step status %q (must be pending, in_progress, done, skipped, or failed)", st.Status)
		}
		next.Steps = append(next.Steps, PlanStep{Title: title, Status: status, Note: clipPlanText(strings.TrimSpace(st.Note), maxPlanRunes)})
	}
	for _, f := range findings {
		if trimmed := clipPlanText(strings.TrimSpace(f), maxPlanRunes); trimmed != "" {
			next.Findings = append(next.Findings, trimmed)
		}
	}
	if !next.HasSteps() && next.Note == "" {
		return Plan{}, toolerr.New("plan requires Goal, Steps, Findings, or Note")
	}
	return next, nil
}

// PlanGet returns the plan and the note of this workspace. ok is false without both.
func (rt *Runtime) PlanGet() (p Plan, ok bool) {
	rt.planMu.Lock()
	defer rt.planMu.Unlock()
	p, err := rt.planLocked()
	return p, err == nil && (p.HasSteps() || p.Note != "")
}

// PlanClear deletes the plan and the note, and reports whether there was one.
func (rt *Runtime) PlanClear() (bool, error) {
	rt.planMu.Lock()
	defer rt.planMu.Unlock()
	err := os.Remove(rt.planFile())
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, toolerr.Newf("The plan could not be deleted: %s", err)
	}
	return true, nil
}

// ActivePlans returns the plan for the console, without secrets.
func (rt *Runtime) ActivePlans() []Plan {
	p, ok := rt.PlanGet()
	if !ok {
		return nil
	}
	return []Plan{eachText(p, rt.ForLog)}
}

func samePlan(a, b Plan) bool {
	return string(encodePlan(Plan{Goal: a.Goal, Steps: a.Steps, Findings: a.Findings})) ==
		string(encodePlan(Plan{Goal: b.Goal, Steps: b.Steps, Findings: b.Findings}))
}

func encodePlan(p Plan) []byte {
	raw, _ := json.Marshal(p) // It has only texts and times.
	return raw
}

// writePrivate puts a file in the data folder in one step, so that a crash leaves
// the old or the new one, and two servers never mix theirs.
func writePrivate(name string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(name), filepath.Base(name)+".*.tmp") // Mode 0600.
	if err != nil {
		return err
	}
	_, err = temp.Write(data)
	if err = errors.Join(err, temp.Close()); err == nil {
		err = os.Rename(temp.Name(), name)
	}
	if err != nil {
		_ = os.Remove(temp.Name())
	}
	return err
}

// eachText puts every text of p through a filter. It changes the steps and
// findings of p itself.
func eachText(p Plan, filter func(string) string) Plan {
	p.Goal, p.Note = filter(p.Goal), filter(p.Note)
	for i := range p.Steps {
		p.Steps[i].Title, p.Steps[i].Note = filter(p.Steps[i].Title), filter(p.Steps[i].Note)
	}
	for i := range p.Findings {
		p.Findings[i] = filter(p.Findings[i])
	}
	return p
}

func clipPlanText(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + "…"
}
