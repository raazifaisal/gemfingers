package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gemfingers/internal/config"
)

const repair = `name: bug-repair
use when: a test fails or a user reports an error
level: build
tools: read_file, edit_file, check
folders: src, tests
do not change: tests/fixtures, package.json
checks: npm test -- --related
complete when: the failed test passes, and no other test fails
rules:
- Show the failure before you change the code.
- Do not change a test to make it pass.
`

func TestTheTextOfARoleIsWrittenAgainFromWhatTheServerReads(t *testing.T) {
	r, err := parseRole("\n\r\n  Name :  bug-repair\r\n" + strings.Repeat("\n", 300) + `rules:
-   Show the failure   before you change the code.

- Do not change a test to make it pass.
Do Not Change: ./tests/fixtures/, package.json, package.json
Level: Build
TOOLS: read_file,edit_file ,check
folders: src/, tests
use when:	a test fails or a user reports an error
complete when: the failed test passes, and no other test fails
checks: npm test -- --related`)
	if err != nil || r.Text != repair {
		t.Fatalf("%v\n%s", err, r.Text)
	}
	again, err := parseRole(r.Text)
	if err != nil || again.Text != r.Text || again.Level != Build || len(again.Tools) != 3 || again.Folders[1] != "tests" || again.Keep[0] != "tests/fixtures" || again.UseWhen != "a test fails or a user reports an error" {
		t.Fatalf("%v %+v", err, again)
	}
}

func TestARoleTextHidesNothing(t *testing.T) {
	small := "name: x\nuse when: y\nlevel: look\n"
	if _, err := parseRole(small); err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]string{
		small + "level: wide\n":                                             "two lines",
		small + "Level : wide\n":                                            "two lines",
		"level: wide\n" + small:                                             "two lines",
		small + "rules:\n- a\nlevel: wide\n":                                "two lines",
		small + "l\u0435vel: wide\n":                                        "line 4", // A Cyrillic letter.
		small + "le\u200bvel: wide\n":                                       "U+200B",
		small + "checks: a\u202eb\n":                                        "U+202E",
		small + "checks: a\u2028level: wide\n":                              "U+2028",
		small + "checks: a\rlevel: wide\n":                                  "U+000D",
		small + "checks: a\u3164b\n":                                        "U+3164",
		small + "checks: a\u2800b\n":                                        "U+2800",
		small + "checks: a\ufe0fb\n":                                        "U+FE0F",
		small + "checks: a\U000e0041b\n":                                    "U+E0041",
		small + "checks: a\u00a0b\n":                                        "U+00A0",
		small + "checks: a\u0301\u0301\u0301\u0301\u0301b\n":                "U+0301",
		small + "checks: a\xffb\n":                                          "UTF-8",
		small + "checks: a\x00b\n":                                          "U+0000",
		small + "note for Gemini: do more\n":                                "line 4",
		small + "- a rule without its heading\n":                            "line 4",
		small + "rules: do this\n":                                          "own line",
		small + "folders:\n":                                                "empty",
		small + "rules:\n" + strings.Repeat("- a\n", 11):                    "10 rules",
		small + "checks: " + strings.Repeat("a", 4<<10):                     "4096",
		small + "tools: read_file, do_everything\n":                         "do_everything",
		small + "tools: server_info\n":                                      "server_info",
		small + "folders: ../other\n":                                       "outside",
		small + "folders: src/../../other\n":                                "outside",
		small + "folders: /etc\n":                                           "outside",
		small + "folders: ~/x\n":                                            "outside",
		small + "folders: .\n":                                              "whole project",
		small + "do not change: *.lock\n":                                   "pattern",
		small + "folders: " + strings.Repeat("a,", 20) + "b\n":              "",
		small + "folders: " + places(21) + "\n":                             "20",
		"name: x\nuse when: y\n":                                            "level",
		"use when: y\nlevel: look\n":                                        "name",
		"name: x\nlevel: look\n":                                            "use when",
		"name: ../x\nuse when: y\nlevel: look\n":                            "a-z",
		"name: X\nuse when: y\nlevel: look\n":                               "a-z",
		"name: x/y\nuse when: y\nlevel: look\n":                             "a-z",
		"name: none\nuse when: y\nlevel: look\n":                            "none",
		"name: " + strings.Repeat("a", 41) + "\nuse when: y\nlevel: look\n": "40",
		"name: x\nuse when: y\nlevel: owner\n":                              "owner",
		"":                                                                  "name",
	} {
		r, err := parseRole(text)
		if want == "" {
			if err != nil || len(r.Folders) != 2 {
				t.Errorf("%q: %v %v", text, err, r.Folders)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.80q: got %v, want %q", text, err, want)
		}
	}
}

func places(n int) string {
	var out []string
	for i := range n {
		out = append(out, "a"+strings.Repeat("b", i))
	}
	return strings.Join(out, ", ")
}

// deskLab has a console and an owner who decides.
type deskLab struct {
	*Runtime
	t *testing.T
}

func newDesk(t *testing.T) *deskLab {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	rt := newTestRuntime(t, 1000)
	rt.SetAddresses("http://127.0.0.1:22500/web", "")
	return &deskLab{rt, t}
}

func (d *deskLab) must(text string, err error) string {
	d.t.Helper()
	if err != nil {
		d.t.Fatal(err)
	}
	return text
}

// waits returns the only request on the owner's list.
func (d *deskLab) waits() Approval {
	d.t.Helper()
	list := d.PendingApprovals()
	if len(list) != 1 || list[0].Kind != KindRole {
		d.t.Fatalf("%d requests wait: %+v", len(list), list)
	}
	return list[0]
}

func (d *deskLab) accepted(text string) {
	d.t.Helper()
	d.must(d.DraftRole("s", text))
	if !d.DecideApproval(d.waits().ID, true) {
		d.t.Fatal("not accepted")
	}
}

func roleOf(name string, lines ...string) string {
	return "name: " + name + "\nuse when: always\n" + strings.Join(lines, "\n") + "\n"
}

func TestADraftHasNoEffectBeforeTheOwnerAcceptsIt(t *testing.T) {
	d := newDesk(t)
	file := filepath.Join(config.WorkspaceData("roles", d.Workspace), "docs.md")
	text := d.must(d.DraftRole("s", roleOf("docs", "level: look")))
	draft := d.waits()
	if !strings.Contains(text, draft.ID) || !strings.Contains(text, "22500") || draft.Text != roleOf("docs", "level: look") {
		t.Errorf("%s\n%+v", text, draft)
	}
	if _, err := d.UseRole("s", "docs"); err == nil {
		t.Error("a draft was used")
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("a draft is stored as a role")
	}
	if !d.DecideApproval(draft.ID, true) || len(d.PendingApprovals()) != 0 {
		t.Fatal("not accepted")
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}
	d.must(d.UseRole("s", "docs"))
	if d.Effective() != Look {
		t.Error("the role does not hold")
	}

	// The owner deletes a draft, and an accepted draft is no consent to anything else.
	d.must(d.DraftRole("s", roleOf("other", "level: look")))
	if !d.DecideApproval(d.waits().ID, false) || len(d.PendingApprovals()) != 0 || len(d.Roles()) != 1 {
		t.Error("the draft is still there")
	}
}

func TestADraftDoesNotReplaceAnAcceptedRole(t *testing.T) {
	d := newDesk(t)
	d.accepted(roleOf("docs", "level: look"))
	d.must(d.UseRole("s", "docs"))
	if text := d.must(d.DraftRole("s", roleOf("docs", "level: look"))); len(d.PendingApprovals()) != 0 {
		t.Errorf("the accepted text waits again: %s", text)
	}
	d.must(d.DraftRole("s", roleOf("docs", "level: wide")))
	first := d.waits()
	if !strings.Contains(first.Reason, "replaces") {
		t.Errorf("the owner does not learn that this replaces a role: %s", first.Reason)
	}
	d.must(d.UseRole("s", "docs"))
	if r, err := d.Role("docs"); err != nil || r.Level != Look || d.Effective() != Look {
		t.Errorf("the draft is active: %+v %v", r, err)
	}
	// A new text gets a new number, so a click never accepts what the owner has not seen.
	d.must(d.DraftRole("s", roleOf("docs", "level: build")))
	second := d.waits()
	if second.ID == first.ID || d.DecideApproval(first.ID, true) || d.AcceptRole(first.ID, first.Text) == nil {
		t.Error("the old draft was accepted")
	}
	if !d.DecideApproval(second.ID, true) {
		t.Fatal("not accepted")
	}
	// It allows more than the role that is active, and the owner did not agree to that change.
	if d.Effective() != Look {
		t.Error("a new text gave the active role more")
	}
	if _, err := d.UseRole("s", "docs"); err == nil || d.Effective() != Look {
		t.Errorf("more access without a click: %v", err)
	}
	if !strings.Contains(d.waits().Text, "level: look") || !strings.Contains(d.waits().Text, roleOf("docs", "level: build")) {
		t.Errorf("the owner does not see the change: %s", d.waits().Text)
	}
	d.DecideApproval(d.waits().ID, true)
	d.must(d.UseRole("s", "docs"))
	if d.Effective() != Build {
		t.Error("the click had no effect")
	}
	// A text that takes more away holds at once.
	d.accepted(roleOf("docs", "level: look"))
	if d.Effective() != Look {
		t.Error("the owner made the active role smaller, and it did not hold")
	}
}

func TestTheOwnerCorrectsADraft(t *testing.T) {
	d := newDesk(t)
	d.accepted(roleOf("taken", "level: look"))
	d.must(d.DraftRole("s", roleOf("docs", "level: wide")))
	id := d.waits().ID
	for _, bad := range []string{"", "level: look", roleOf("docs", "level: look", "folders: ../x"), roleOf("taken", "level: wide")} {
		if err := d.AcceptRole(id, bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	d.waits() // It is still there after an error.
	if err := d.AcceptRole(id, strings.ReplaceAll(roleOf("docs", "level: look"), "\n", "\r\n")); err != nil {
		t.Fatal(err)
	}
	if r, err := d.Role("docs"); err != nil || r.Level != Look || r.Text != roleOf("docs", "level: look") {
		t.Errorf("%+v %v", r, err)
	}
	if r, _ := d.Role("taken"); r.Level != Look {
		t.Error("the correction replaced another role")
	}
}

func TestMoreAccessNeedsOneClickForThisChangeOnly(t *testing.T) {
	d := newDesk(t)
	d.accepted(roleOf("small", "level: look", "tools: read_file"))
	d.accepted(roleOf("same", "level: look", "tools: read_file"))
	d.accepted(roleOf("shell", "level: look", "tools: read_file, run_command"))
	d.accepted(roleOf("high", "level: build", "tools: read_file"))
	d.accepted(roleOf("free", "level: look"))
	d.must(d.UseRole("s", "small"))
	for _, name := range []string{"shell", "high", "free", ""} {
		change := func() error {
			_, err := d.UseRole("s", name)
			if name == "" {
				_, err = d.LeaveRole("s")
			}
			return err
		}
		err := change()
		if r, ok := d.ActiveRole(); err == nil || !ok || r.Name != "small" {
			t.Fatalf("%q without a click: %v %v", name, r.Name, err)
		}
		if id := d.waits().ID; !strings.Contains(err.Error(), id) || !strings.Contains(err.Error(), "22500") {
			t.Errorf("Gemini cannot tell the owner what to do: %v", err)
		}
		if _, ok := d.ConsumeKind("s", KindRole, d.waits().Text); ok {
			t.Fatal("a request without a click was used")
		}
		if change() == nil {
			t.Fatal("asking twice was enough")
		}
		d.DecideApproval(d.waits().ID, true)
		if err := change(); err != nil {
			t.Fatal(err)
		}
		d.must(d.UseRole("s", "small")) // Less, so at once.
		if err := change(); err == nil {
			t.Errorf("%q: one click was good for two changes", name)
		}
		d.DecideApproval(d.waits().ID, false)
	}
	d.must(d.UseRole("s", "same"))
	if len(d.PendingApprovals()) != 0 {
		t.Error("a role with the same access asked")
	}
}

func TestAClickIsNotGoodForATextThatChangedSince(t *testing.T) {
	d := newDesk(t)
	d.accepted(roleOf("small", "level: look"))
	d.accepted(roleOf("big", "level: build", "tools: read_file"))
	d.must(d.UseRole("s", "small"))
	_, _ = d.UseRole("s", "big")
	d.DecideApproval(d.waits().ID, true)
	d.accepted(roleOf("big", "level: build"))
	if _, err := d.UseRole("s", "big"); err == nil {
		t.Error("the click for the old text opened the new one")
	}
	if _, err := d.LeaveRole("s"); err == nil {
		t.Error("the click for a role was good for leaving it")
	}
	// Another client did not get this click.
	d.Session("other", "client:other")
	if _, err := d.UseRole("other", "big"); err == nil {
		t.Error("another client used the click")
	}
}

func TestARoleNeverGivesMoreThanTheOwner(t *testing.T) {
	d := newDesk(t)
	d.accepted(roleOf("wide", "level: wide"))
	d.accepted(roleOf("small", "level: look"))
	d.must(d.UseRole("s", "wide"))
	if d.Effective() != Build {
		t.Error("the role gave more than the owner's level")
	}
	d.must(d.UseRole("s", "small"))
	if err := d.SetLevel(Look, 0); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func() (string, error){
		"use": func() (string, error) { return d.UseRole("s", "wide") }, "leave": func() (string, error) { return d.LeaveRole("s") },
	} {
		if _, err := change(); err == nil || !strings.Contains(err.Error(), "gemfingers level build") {
			t.Errorf("%s in look: %v", name, err)
		}
	}
	if err := d.MayUse("role"); err != nil {
		t.Error(err)
	}
	d.must(d.DraftRole("s", roleOf("x", "level: look")))
}

func TestTwoChangesAtTheSameTime(t *testing.T) {
	d := newDesk(t)
	d.accepted(roleOf("small", "level: look", "tools: read_file"))
	d.accepted(roleOf("big", "level: build"))
	// A slow clock keeps rt.mu long enough for the other change to read the same state.
	d.levels.clock = func() time.Time { time.Sleep(2 * time.Millisecond); return time.Now() }
	for range 10 {
		d.setRole(nil)
		d.roles.active = nil
		var wg sync.WaitGroup
		wg.Go(func() {
			if _, err := d.UseRole("s", "small"); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() { _, _ = d.UseRole("s", "big") })
		wg.Wait()
		r, ok := d.ActiveRole()
		if !ok || r.Name != "small" {
			t.Fatalf("the role %q won over a smaller one without a click", r.Name)
		}
		if d.rights().role.Name != r.Name {
			t.Fatalf("the text is of %s, and the limits are of %s", r.Name, d.rights().role.Name)
		}
	}
}

func TestTheListOfDraftsStaysShort(t *testing.T) {
	d := newDesk(t)
	item := d.RequestApproval("s", "rm -rf /", "why")
	for i := range 200 {
		_, err := d.DraftRole("s", roleOf("r"+strings.Repeat("x", i%10), "level: look", "checks: "+strings.Repeat("y", i+1)))
		if (i%10 < maxDrafts) != (err == nil) {
			t.Fatalf("draft %d: %v", i, err)
		}
	}
	if list := d.PendingApprovals(); len(list) != maxDrafts+1 || !d.DecideApproval(item.ID, true) {
		t.Errorf("%d requests wait", len(list))
	}
}

func TestAConsoleIsNecessary(t *testing.T) {
	d := newDesk(t)
	d.accepted(roleOf("small", "level: look"))
	d.must(d.UseRole("s", "small"))
	d.SetAddresses("", "")
	if _, err := d.DraftRole("s", roleOf("x", "level: look")); err == nil {
		t.Error("a draft waits where nobody can see it")
	}
	if _, err := d.LeaveRole("s"); err == nil || !strings.Contains(err.Error(), "start") {
		t.Errorf("%v", err)
	}
	d.SetYolo(true)
	d.SetAddresses("http://127.0.0.1:22500/web", "")
	if _, err := d.LeaveRole("s"); err == nil {
		t.Error("yolo gave more access without a click")
	}
}

func TestARoleWithPlacesNeedsTheSandbox(t *testing.T) {
	d := newDesk(t)
	d.sandboxEnabled = false
	for _, line := range []string{"folders: src", "do not change: src"} {
		if err := os.MkdirAll(filepath.Join(d.Workspace, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := d.DraftRole("s", roleOf("x", "level: build", line)); err == nil || !strings.Contains(err.Error(), "sandbox") {
			t.Errorf("%s: %v", line, err)
		}
	}
}

func TestADamagedRoleFileIsNoRole(t *testing.T) {
	d := newDesk(t)
	d.accepted(roleOf("good", "level: look"))
	dir := config.WorkspaceData("roles", d.Workspace)
	for name, text := range map[string]string{"bad.md": "x", "other.md": roleOf("good", "level: wide"), "Up.md": roleOf("up", "level: wide")} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if list := d.Roles(); len(list) != 1 || list[0].Name != "good" {
		t.Errorf("%+v", list)
	}
	for _, name := range []string{"bad", "other", "Up", "../roles/good", "good.md", "", "missing"} {
		if _, err := d.UseRole("s", name); err == nil {
			t.Errorf("%q was used", name)
		}
	}
}

func TestWhatAllowsMore(t *testing.T) {
	look, build := RoleLimits{Level: Look}, RoleLimits{Level: Build}
	in := func(level Level, tools, folders, keep string) *RoleLimits {
		return &RoleLimits{Level: level, Tools: strings.Fields(tools), Folders: strings.Fields(folders), Keep: strings.Fields(keep)}
	}
	for _, c := range []struct {
		now, next *RoleLimits
		want      string
	}{
		{nil, &build, ""},
		{&build, &look, ""},
		{&look, &build, "level: build, now look"},
		{&build, nil, "no role at all; level: wide, now build"},
		{in(Wide, "", "", ""), nil, "no role at all"}, // Leave always needs a click.
		{in(Wide, "", "", ""), in(Wide, "", "", ""), ""},
		{in(Build, "read_file", "", ""), in(Build, "read_file role workspace_context", "", ""), ""},
		{in(Build, "read_file", "", ""), in(Build, "read_file manage_task", "", ""), "tools: manage_task"},
		{in(Build, "read_file execute", "", ""), in(Build, "read_file run_command", "", ""), "tools: run_command"},
		{in(Build, "", "src docs", ""), in(Build, "", "docs/api src", ""), ""},
		{in(Build, "", "src", ""), in(Build, "", "src docs src2", ""), "folders: docs, src2"},
		{in(Build, "", "src/a", ""), in(Build, "", "src", ""), "folders: src"},
		{in(Build, "", "src", ""), in(Build, "", "SRC", ""), "folders: SRC"}, // It can be another folder.
		{in(Build, "", "src", ""), in(Build, "", "", ""), "folders: the whole project"},
		{in(Build, "", "src", ""), in(Look, "", "", ""), "folders: the whole project"}, // In any point.
		{in(Build, "", "", "a b/c"), in(Build, "", "", "b a"), ""},
		{in(Build, "", "", "a b"), in(Build, "", "", "a b/c"), "can change: b"},
		{in(Build, "", "", "a"), in(Build, "", "src", ""), "can change: a"},
		{in(Build, "", "src", "a"), nil, "no role at all; level: wide, now build; folders: the whole project; can change: a"},
	} {
		if got := strings.Join(more(c.now, c.next), "; "); got != c.want {
			t.Errorf("from %v to %v: %q, want %q", c.now, c.next, got, c.want)
		}
	}
}

// The same through the whole way, with places that the sandbox enforces.
func TestAnotherFolderNeedsAClick(t *testing.T) {
	d := newDesk(t)
	if !d.SandboxActive() || !sandboxSharesLocalhost {
		t.Skip("no sandbox of macOS")
	}
	for _, dir := range []string{"src", "docs"} {
		if err := os.MkdirAll(filepath.Join(d.Workspace, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	d.accepted(roleOf("src", "level: build", "folders: src"))
	d.accepted(roleOf("docs", "level: build", "folders: docs"))
	d.accepted(roleOf("kept", "level: build", "folders: src", "do not change: docs"))
	if _, err := d.DraftRole("s", roleOf("typo", "level: build", "do not change: d\u043ecs")); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("a name that only looks like docs: %v", err)
	}
	d.must(d.UseRole("s", "src"))
	if _, err := d.UseRole("s", "docs"); err == nil || !strings.Contains(err.Error(), "folders: docs") {
		t.Errorf("%v", err)
	}
	d.must(d.UseRole("s", "kept"))
	if _, err := d.UseRole("s", "src"); err == nil || !strings.Contains(err.Error(), "can change: docs") {
		t.Errorf("%v", err)
	}
	if err := d.MayUse("write_file", "docs/a"); err == nil {
		t.Error("the limits do not hold")
	}
}
