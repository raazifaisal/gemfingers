package runtime

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/toolerr"
)

const (
	// draftTTL is long, because the owner reads and corrects a draft. A restart ends it.
	draftTTL  = 24 * time.Hour
	maxDrafts = 5
)

// roles is the part of the Runtime that belongs to this file. One role holds for
// the whole server: the server cannot see chats, and Gemini opens new sessions by
// itself, so a role for one session would end without anybody's decision.
type roles struct {
	changing sync.Mutex // Held from the comparison to the end of a change.
	active   *Role      // rt.mu guards it.
}

// ActiveRole returns the role that holds now, with the text from its start.
func (rt *Runtime) ActiveRole() (Role, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.roles.active == nil {
		return Role{}, false
	}
	return *rt.roles.active, true
}

// Role returns the text that the owner has accepted under this name.
func (rt *Runtime) Role(name string) (Role, error) {
	if err := checkRoleName(name); err != nil {
		return Role{}, err
	}
	raw, err := os.ReadFile(filepath.Join(rt.rolesDir(), name+".md"))
	if errors.Is(err, fs.ErrNotExist) {
		return Role{}, toolerr.Newf("There is no accepted role %q. Call role with Action \"list\" to see them.", name)
	}
	if err != nil {
		return Role{}, toolerr.Newf("The role %q cannot be read: %s", name, err)
	}
	r, err := parseRole(string(raw))
	if err == nil && r.Name != name {
		err = toolerr.Newf("it has the name %q", r.Name)
	}
	if err != nil {
		return Role{}, toolerr.Newf("The file of the role %q is damaged: %s", name, err)
	}
	return r, nil
}

// Roles lists the accepted roles. A damaged file is not one.
func (rt *Runtime) Roles() []Role {
	entries, _ := os.ReadDir(rt.rolesDir())
	var out []Role
	for _, entry := range entries {
		if name, ok := strings.CutSuffix(entry.Name(), ".md"); ok {
			if r, err := rt.Role(name); err == nil {
				out = append(out, r)
			}
		}
	}
	return out
}

func (rt *Runtime) rolesDir() string { return config.WorkspaceData("roles", rt.Workspace) }

// newRole reads a text that nobody has accepted yet, and also looks at its places.
func (rt *Runtime) newRole(text string) (Role, error) {
	r, err := parseRole(text)
	if err != nil {
		return Role{}, err
	}
	limits, err := rt.realPlaces(&r.RoleLimits)
	if err != nil {
		return Role{}, err
	}
	for i, rel := range limits.Keep {
		if _, err := os.Lstat(filepath.Join(rt.Root(), rel)); err != nil {
			return Role{}, toolerr.Newf("%s in \"do not change\" does not exist, so it would protect nothing. Correct the name, or leave it out", r.Keep[i])
		}
	}
	return r, nil
}

// DraftRole puts the text of a role on the list of the owner. It has no effect
// before he accepts it.
func (rt *Runtime) DraftRole(sessionID, text string) (string, error) {
	r, err := rt.newRole(rt.values().Net(text))
	if err != nil {
		return "", toolerr.Newf("The draft was not taken: %s.", strings.TrimSuffix(err.Error(), "."))
	}
	reason := fmt.Sprintf("a draft of the new role %q", r.Name)
	if old, err := rt.Role(r.Name); err == nil {
		if old.Text == r.Text {
			return fmt.Sprintf("The owner has already accepted exactly this text of the role %q. Start it with Action \"use\".", r.Name), nil
		}
		reason = fmt.Sprintf("a new text for the role %q. It replaces the text that you have accepted", r.Name)
	}
	reason += ". The server will enforce: " + r.RoleLimits.String()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	where, err := rt.consoleLocked()
	if err != nil {
		return "", err
	}
	rt.pruneApprovalsLocked()
	drafts := 0
	for id, item := range rt.approvals {
		switch {
		case item.draft == r.Name && item.Text != r.Text:
			delete(rt.approvals, id)
		case item.draft == r.Name:
			return rt.waitsTextLocked(r.Name, id, where), nil
		case item.draft != "":
			drafts++
		}
	}
	if drafts >= maxDrafts {
		return "", toolerr.Newf("%d drafts wait for the owner already. Ask him to accept or delete them first %s.", drafts, rt.pagesLocked(where))
	}
	owner, _ := rt.scopeKeyLocked(sessionID)
	item := Approval{
		ID: secret(9), SessionID: sessionID, Kind: KindRole, Text: r.Text, Reason: reason,
		Created: time.Now().Format("15:04:05"), Expires: wallClock().Add(draftTTL),
		owner: owner, workspace: rt.Root(), draft: r.Name, brief: rt.briefFor(r.Text),
	}
	if rt.approvals == nil {
		rt.approvals = map[string]Approval{}
	}
	rt.approvals[item.ID] = item
	return rt.waitsTextLocked(r.Name, item.ID, where), nil
}

func (rt *Runtime) waitsTextLocked(name, id, where string) string {
	return fmt.Sprintf("The draft of the role %q waits for the owner and has no effect yet. Ask him to read and accept it: request %s %s. Then start it with Action \"use\".", name, id, rt.pagesLocked(where))
}

// consoleLocked is where the owner decides. Without a console nobody can, and
// then a role is not a question that the server may answer itself.
func (rt *Runtime) consoleLocked() (string, error) {
	if rt.levels.console == "" {
		return "", toolerr.New("Only the owner can allow this, on the audit page, and this server has none. It is there after a start with \"gemfingers serve\". A restart also ends the active role.")
	}
	return rt.levels.console, nil
}

// IsDraft reports whether this is the text of a role, and not a change of it.
func (a Approval) IsDraft() bool { return a.draft != "" }

// AcceptRole stores a draft. text is what the owner had before him when he
// accepted it, with his corrections. Only the owner may cause this call.
func (rt *Runtime) AcceptRole(id, text string) error {
	rt.roles.changing.Lock()
	defer rt.roles.changing.Unlock()
	rt.mu.Lock()
	rt.pruneApprovalsLocked()
	item := rt.approvals[id]
	rt.mu.Unlock()
	if !item.IsDraft() {
		return errors.New("this draft is not there any more: its time is over, or Gemini has sent a new text. Nothing was accepted. Load the page again and read it")
	}
	r, err := rt.newRole(text)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(rt.rolesDir(), r.Name+".md")); err == nil && r.Name != item.draft {
		return fmt.Errorf("there is already a role %q, and this was a draft of %q. Take another name", r.Name, item.draft)
	}
	if err := writePrivate(filepath.Join(rt.rolesDir(), r.Name+".md"), []byte(r.Text)); err != nil {
		return fmt.Errorf("the role could not be saved, so nothing was changed: %w", err)
	}
	rt.mu.Lock()
	delete(rt.approvals, id)
	rt.mu.Unlock()
	// The owner has read the text, but not what it adds to the role that is active
	// now. So a smaller text holds at once, and another one with the next "use".
	if now, ok := rt.ActiveRole(); ok && now.Name == r.Name && len(more(&now.RoleLimits, &r.RoleLimits)) == 0 {
		_, warning, err := rt.activate(&r)
		if err != nil {
			return fmt.Errorf("the role was saved, but the active role keeps its old limits: %w", err)
		}
		if warning != "" {
			return fmt.Errorf("the role was saved and is active. %s", warning)
		}
	}
	return nil
}

// UseRole starts an accepted role. When it allows more than the active one in any
// point, the owner must agree to exactly this change.
func (rt *Runtime) UseRole(sessionID, name string) (string, error) {
	return rt.changeRole(sessionID, "role.use", func() (*Role, error) {
		r, err := rt.Role(name)
		return &r, err
	})
}

// LeaveRole ends the active role.
func (rt *Runtime) LeaveRole(sessionID string) (string, error) {
	return rt.changeRole(sessionID, "role.leave", func() (*Role, error) { return nil, nil })
}

func (rt *Runtime) changeRole(sessionID, tool string, read func() (*Role, error)) (string, error) {
	rt.roles.changing.Lock()
	defer rt.roles.changing.Unlock()
	next, err := read() // With the lock: the owner can accept a new text at any moment.
	if err != nil {
		return "", err
	}
	rt.mu.Lock()
	rt.levelTimeLocked()
	now, looks := rt.roles.active, error(nil)
	if rt.levels.owner == Look {
		looks = rt.levelErrorLocked(tool, "a role can be read and drafted, but not changed")
	}
	where, noConsole := rt.consoleLocked()
	rt.mu.Unlock()
	switch {
	case looks != nil:
		return "", looks
	case next == nil && now == nil:
		return "No role is active.", nil
	case next != nil && now != nil && now.Text == next.Text:
		return rt.roleStarted(next, "is active already"), nil
	}
	var click Approval
	if points := more(limitsOf(now), limitsOf(next)); len(points) > 0 {
		if noConsole != nil {
			return "", noConsole
		}
		text := changeText(now, next, points)
		var ok bool
		if click, ok = rt.ConsumeKind(sessionID, KindRole, text); !ok {
			item := rt.RequestKind(sessionID, KindRole, text, fmt.Sprintf("a change of the role that allows more than the role %q", now.Name))
			return "", toolerr.Newf("Refused: this allows more than the active role %q (%s). Only the owner can allow it. Ask him to %s. Then send the same call again within 5 minutes.",
				now.Name, strings.Join(points, "; "), rt.howToApprove(item.ID, where))
		}
	}
	stopped, warning, err := rt.activate(next)
	if err != nil {
		rt.returnApproval(click)
		return "", err
	}
	text := "No role is active now. Only the level of the owner holds."
	if next != nil {
		text = rt.roleStarted(next, "is active now")
	}
	if stopped > 0 {
		text = fmt.Sprintf("This stopped %d running command(s) that could do more.\n", stopped) + text
	}
	if warning != "" {
		text = "WARNING: " + warning + "\n" + text
	}
	return text, nil
}

func (rt *Runtime) roleStarted(r *Role, what string) string {
	return fmt.Sprintf("The role %q %s, for every chat on this server, until Action \"leave\" or a restart. The server holds you to: %s. Follow the other lines yourself:\n\n%s", r.Name, what, r.RoleLimits, r.Text)
}

// activate starts the role, or ends it with nil. The caller holds roles.changing.
func (rt *Runtime) activate(r *Role) (stopped int, warning string, err error) {
	if stopped, warning, err = rt.startRole(limitsOf(r)); err == nil {
		rt.mu.Lock()
		rt.roles.active = r
		rt.mu.Unlock()
	}
	return stopped, warning, err
}

func limitsOf(r *Role) *RoleLimits {
	if r == nil {
		return nil
	}
	return &r.RoleLimits
}

// more lists the points in which next allows more than now. Nil is no role, which
// allows all. The level of the owner is not in it: he can raise it later.
func more(now, next *RoleLimits) []string {
	if now == nil {
		return nil
	}
	var out []string
	if next == nil {
		next, out = &RoleLimits{Level: Wide}, []string{"no role at all"}
	}
	if next.Level > now.Level {
		out = append(out, fmt.Sprintf("level: %s, now %s", next.Level, now.Level))
	}
	tools := next.Tools
	if len(tools) == 0 {
		tools = RoleTools
	}
	if tools = slices.DeleteFunc(slices.Clone(tools), now.has); len(tools) > 0 {
		out = append(out, "tools: "+strings.Join(tools, ", "))
	}
	if len(now.Folders) > 0 {
		added := slices.DeleteFunc(slices.Clone(next.Folders), func(dir string) bool { return inOne(dir, now.Folders) })
		if len(next.Folders) == 0 {
			added = []string{"the whole project"}
		}
		if len(added) > 0 {
			out = append(out, "folders: "+strings.Join(added, ", "))
		}
	}
	if open := slices.DeleteFunc(slices.Clone(now.Keep), func(name string) bool { return inOne(name, next.Keep) }); len(open) > 0 {
		out = append(out, "can change: "+strings.Join(open, ", "))
	}
	return out
}

// changeText is what the owner agrees to. Both roles are in it completely, so his
// click is not good any more when one of them changes.
func changeText(now, next *Role, points []string) string {
	text := fmt.Sprintf("Leave the role %q. No role is active after that.\n", now.Name)
	if next != nil {
		text = fmt.Sprintf("Change from the role %q to the role %q.\n", now.Name, next.Name)
	}
	text += "This allows more:\n- " + strings.Join(points, "\n- ") + "\n\nNow, the role " + now.Name + ":\n" + now.Text
	if next != nil {
		text += "\nAfter it, the role " + next.Name + ":\n" + next.Text
	}
	return text
}

// startRole makes x the role, or ends the role with nil. The caller has the
// owner's consent when this allows more than before. The role holds first, then
// the commands from before end, and then nothing can make a second name for a
// kept file any more while startRole looks for one.
func (rt *Runtime) startRole(x *RoleLimits) (stopped int, warning string, err error) {
	x, err = rt.realPlaces(x)
	if err != nil {
		return 0, "", err
	}
	before := rt.setRole(x)
	stopped, left := rt.settle()
	if x.hasPlaces() && x.Level != Look {
		if err := rt.secondName(x); err != nil {
			rt.setRole(before)
			// Another session can have started a command with the rights of x.
			if _, left := rt.settle(); left != nil {
				err = toolerr.Newf("%s %s", err, left)
			}
			return stopped, "", err
		}
	}
	if left != nil {
		warning = left.Error()
	}
	return stopped, warning, nil
}

func (rt *Runtime) setRole(x *RoleLimits) (before *RoleLimits) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	before, rt.levels.role = rt.levels.role, x
	if len(more(x, before)) > 0 {
		rt.waits.falls++
	}
	return before
}

// realPlaces returns x with its places as the disk writes them.
func (rt *Runtime) realPlaces(x *RoleLimits) (*RoleLimits, error) {
	if x = x.clone(); !x.hasPlaces() {
		return x, nil
	}
	if !rt.SandboxActive() || !sandboxSharesLocalhost {
		return nil, errNoPlaces
	}
	for _, list := range [][]string{x.Folders, x.Keep} {
		for i, rel := range list {
			path, err := rolePlace(rt.Root(), rel)
			if err != nil {
				return nil, err
			}
			if list[i], err = filepath.Rel(rt.Root(), path); err != nil {
				return nil, toolerr.New(err.Error())
			}
		}
	}
	return x, nil
}
