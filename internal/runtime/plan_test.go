package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func set(t *testing.T, rt *Runtime, goal, note string, steps ...PlanStep) Plan {
	t.Helper()
	p, err := rt.PlanSet(goal, steps, nil, note)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The plan and the note are for the next chat, so they stay after a restart, and
// the disk is written only when they change.
func TestThePlanAndTheNoteStay(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	ws := t.TempDir()
	rt := New(1000, ws)
	if _, ok := rt.PlanGet(); ok {
		t.Fatal("a plan without a call")
	}
	step := PlanStep{Title: "Find it", Status: "in_progress"}
	old := set(t, rt, "Repair the login", "Purpose: the login\nDone: <a> & b\nNext: the test", step)
	info, err := os.Stat(rt.planFile())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}
	time.Sleep(2 * time.Millisecond) // So that a second write would have another time.
	set(t, rt, "Repair the login", "", step)
	set(t, rt, "", "Purpose: the login\nDone: <a> & b\nNext: the test")
	if same := set(t, rt, "Repair the login", "Purpose: the login\nDone: <a> & b\nNext: the test", step); !same.Updated.Equal(old.Updated) || !same.NoteUpdated.Equal(old.NoteUpdated) {
		t.Errorf("the same plan and note got a new age: %+v, %+v", old, same)
	}
	if now, err := os.Stat(rt.planFile()); err != nil || !os.SameFile(info, now) || !now.ModTime().Equal(info.ModTime()) {
		t.Errorf("the same plan was written again: %v", err)
	}

	// A restart, and then only one of the two changes. The other one keeps its age.
	rt = New(1000, ws)
	if p, ok := rt.PlanGet(); !ok || p.Goal != "Repair the login" || p.Note != "Purpose: the login\nDone: <a> & b\nNext: the test" || len(p.Steps) != 1 || !p.Updated.Equal(old.Updated) {
		t.Fatalf("after a restart: %+v %v", p, ok)
	}
	noted := set(t, rt, "", "Next: the page")
	if noted.Goal != "Repair the login" || len(noted.Steps) != 1 || noted.Note != "Next: the page" || !noted.Updated.Equal(old.Updated) || !noted.NoteUpdated.After(old.NoteUpdated) {
		t.Errorf("a new note: %+v", noted)
	}
	if p := set(t, rt, "Another goal", ""); p.Note != "Next: the page" || len(p.Steps) != 0 || !p.Updated.After(old.Updated) || !p.NoteUpdated.Equal(noted.NoteUpdated) {
		t.Errorf("a new plan: %+v", p)
	}
	if _, ok := New(1000, t.TempDir()).PlanGet(); ok {
		t.Error("another project has this plan")
	}

	// The filter of the logs removes too much rather than too little. A note must
	// come back as it was written.
	words := "Next: password: reset page, token: refresh test\nAuthorization: the header is parsed"
	if p := set(t, rt, "", words); p.Note != words {
		t.Errorf("the note lost words: %q", p.Note)
	}
	set(t, rt, "", "Next: the page")

	// What does not fit changes nothing.
	many := make([]PlanStep, maxPlanSteps)
	for i := range many {
		many[i] = PlanStep{Title: strings.Repeat("ß", maxPlanRunes), Status: "done", Note: strings.Repeat("ß", maxPlanRunes)}
	}
	if _, err := rt.PlanSet("x", nil, nil, strings.Repeat("n", maxNoteBytes+1)); err == nil {
		t.Error("a note over 2 KB was taken")
	}
	if _, err := rt.PlanSet("x", many, nil, ""); err == nil {
		t.Error("a plan over the limit was taken")
	}
	if _, err := rt.PlanSet(" ", nil, nil, ""); err == nil {
		t.Error("an empty plan was taken")
	}
	if p, _ := New(1000, ws).PlanGet(); p.Goal != "Another goal" || p.Note != "Next: the page" {
		t.Errorf("after refused calls: %+v", p)
	}

	if had, err := rt.PlanClear(); !had || err != nil {
		t.Fatal(had, err)
	}
	if left, _ := os.ReadDir(filepath.Dir(rt.planFile())); len(left) != 0 {
		t.Errorf("the folder still has %v", left)
	}
	if _, ok := New(1000, ws).PlanGet(); ok {
		t.Error("a deleted plan is there again")
	}
	if had, err := rt.PlanClear(); had || err != nil {
		t.Error(had, err)
	}
}

func TestADamagedPlanCountsAsNone(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	ws := t.TempDir()
	rt := New(1000, ws)
	if err := writePrivate(rt.planFile(), []byte(`{"goal":"half`)); err != nil {
		t.Fatal(err)
	}
	if p, ok := rt.PlanGet(); ok {
		t.Errorf("half a file is a plan: %+v", p)
	}
	set(t, rt, "New", "")

	// Many calls at once, also of a second server, leave one whole plan.
	var all sync.WaitGroup
	other := New(1000, ws)
	for i, goal := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		who := rt
		if i%2 == 1 {
			who = other
		}
		all.Go(func() {
			if _, err := who.PlanSet(goal, nil, nil, goal+" note"); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if p, ok := rt.PlanGet(); !ok || p.Note != p.Goal+" note" {
		t.Errorf("%+v %v", p, ok)
	}
	if left, _ := os.ReadDir(filepath.Dir(rt.planFile())); len(left) != 1 {
		t.Errorf("the folder has %v", left)
	}
}
