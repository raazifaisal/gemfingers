package server

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/pathid"
	"gemfingers/internal/runtime"
	"gemfingers/internal/settings"
	"gemfingers/internal/toolerr"
)

// Restart ends this server and starts it again with the project of config.json. The
// tokens are on the disk, so the apps stay connected. The commands and everything that
// waits for the owner end.
type Restart struct {
	// Can says why this server cannot do that.
	Can func() error
	// Now gets the folder that was approved, as pathid.Canonical writes it, and all
	// folders that the owner serves.
	Now    func(folder string, served []string)
	Did    bool     // This server has just done it.
	Served []string // From before the switch.
}

// answerTime is between the answer to a switch and the end of this server. Gemini
// sends a call twice within half a second, and both get the answer.
const answerTime = time.Second

// turning is the switch that has begun.
type turning struct {
	mu sync.Mutex
	to string // The folder, as pathid.Canonical writes it. Empty: none.
	// moved: this server has started again for another project, and Gemini has not
	// asked for the new one yet.
	moved bool
	// served are the folders that the owner serves now, and only between these Gemini can
	// choose. The present project is always one of them. They are not in config.json: a
	// new start serves one folder.
	served []string
}

// mostServed keeps the answers to Gemini and to the panel short.
const mostServed = 20

// serveLocked adds a folder, as pathid.Canonical writes it. An entry that leads there now
// is no other project.
func (t *turning) serveLocked(real string) {
	t.served = append(slices.DeleteFunc(t.served, func(one string) bool {
		return one != real && pathid.Same(pathid.Canonical(one), real)
	}), real)
	if i := slices.Index(t.served, real); i < len(t.served)-1 { // It was there.
		t.served = t.served[:len(t.served)-1]
	}
}

func (t *turning) now() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.to
}

// open switches to a folder that the owner names, in the panel or with "gemfingers open".
func (a *about) open(folder string) (string, error) {
	return a.turnTo(folder, pathid.Canonical(folder), settings.OpenProject)
}

// turnTo switches to the folder real. save checks it and writes it to config.json.
func (a *about) turnTo(folder, real string, save func(string) (string, error)) (string, error) {
	if a.opt.Restart.Now == nil {
		return "", errors.New(i18n.T("project.fixed", nil))
	}
	if err := a.opt.Restart.Can(); err != nil { // It can take seconds, so before the lock.
		return "", err
	}
	a.turn.mu.Lock()
	defer a.turn.mu.Unlock()
	name := instance.OneLine(nameAmong(a.turn.served, folder))
	answer := i18n.T("project.switching", map[string]any{"name": name})
	switch {
	case a.turn.to != "" && pathid.Same(a.turn.to, real):
		return answer, nil
	case a.turn.to != "":
		return "", errors.New(i18n.T("project.busy", nil))
	}
	real, err := save(folder)
	if err != nil {
		return "", err
	}
	if pathid.Same(real, a.rt.Root()) {
		return i18n.T("project.already", map[string]any{"name": name}), nil
	}
	a.turn.to = real
	a.turn.serveLocked(real)
	served := slices.Clone(a.turn.served)
	time.AfterFunc(answerTime, func() { a.opt.Restart.Now(real, served) })
	return answer, nil
}

// serve lets Gemini choose one more folder. The present project stays, and its commands
// go on.
func (a *about) serve(folder string) (string, error) {
	if a.opt.Restart.Now == nil {
		return "", errors.New(i18n.T("project.fixed", nil))
	}
	if err := a.opt.Restart.Can(); err != nil { // Gemini could never go there.
		return "", err
	}
	a.turn.mu.Lock()
	defer a.turn.mu.Unlock()
	if a.turn.to != "" {
		return "", errors.New(i18n.T("project.busy", nil))
	}
	real := pathid.Canonical(folder)
	if len(a.turn.served) >= mostServed && !slices.Contains(a.turn.served, real) {
		return "", errors.New(i18n.T("project.too_many", map[string]any{"n": mostServed}))
	}
	real, err := settings.AddProject(folder)
	if err != nil {
		return "", err
	}
	a.turn.serveLocked(real)
	return i18n.T("project.served", map[string]any{"name": instance.OneLine(nameAmong(a.turn.served, real))}), nil
}

// unserve takes a folder away from Gemini.
func (a *about) unserve(folder string) (string, error) {
	a.turn.mu.Lock()
	defer a.turn.mu.Unlock()
	if a.turn.to != "" {
		return "", errors.New(i18n.T("project.busy", nil))
	}
	entry, ok := config.KnownProject(a.turn.served, folder)
	switch {
	case !ok:
		return "", errors.New(i18n.T("project.unknown", map[string]any{"name": instance.OneLine(folder)}))
	case pathid.Same(pathid.Canonical(entry), a.rt.Root()):
		return "", errors.New(i18n.T("project.serves_now", nil))
	}
	name := nameAmong(a.turn.served, entry)
	a.turn.served = slices.DeleteFunc(slices.Clone(a.turn.served), func(one string) bool { return one == entry })
	return i18n.T("project.unserved", map[string]any{"name": instance.OneLine(name)}), nil
}

// projects are the folders that the owner serves, and the present one.
func (a *about) projects() (folders []string, now string) {
	a.turn.mu.Lock()
	folders = slices.Clone(a.turn.served)
	a.turn.mu.Unlock()
	now, ok := config.KnownProject(folders, a.rt.Root())
	if !ok {
		now = a.rt.Root()
		folders = append(folders, now)
	}
	return folders, now
}

func (a *about) nameOf(folder string) string {
	folders, _ := a.projects()
	return nameAmong(folders, folder)
}

func nameAmong(folders []string, folder string) string {
	folders = slices.Clone(folders)
	known, ok := config.KnownProject(folders, folder)
	if !ok {
		known, folders = folder, append(folders, folder)
	}
	for i, name := range config.ProjectNames(folders) {
		if folders[i] == known {
			return name
		}
	}
	return folder
}

// forGemini is what the tool workspace_context can do with the list.
func (a *about) forGemini() runtime.Projects {
	return runtime.Projects{
		List: func() (string, []string) {
			folders, now := a.projects()
			return a.nameOf(now), config.ProjectNames(folders)
		},
		Open: func(name string) (string, error) {
			folders, now := a.projects()
			folder, ok := config.ProjectNamed(folders, name)
			if !ok {
				return "", toolerr.Newf("The owner does not serve a project %q now, so nothing changed. The served projects are: %s. Only the owner can serve another one, with gemfingers serve in its folder.", name, strings.Join(config.ProjectNames(folders), ", "))
			}
			if folder == now && a.turn.now() == "" {
				return "", nil
			}
			if role, on := a.rt.ActiveRole(); on { // A switch ends the role, and with it its limits.
				return "", toolerr.Newf("The role %q is active, so nothing changed. Leave the role first, or ask the owner to switch: gemfingers open.", role.Name)
			}
			if started := a.opt.Started; started.Config.Connect != "" {
				if saved, err := settings.Load(); err == nil {
					for _, key := range started.Changed(saved) {
						if key != "workspace" { // Such as more internet. The owner decides when it begins.
							return "", toolerr.New("The owner has changed settings that count from the next start of the server, so only the owner can switch now: gemfingers open. Nothing changed.")
						}
					}
				}
			}
			if pathid.Canonical(folder) != folder { // Not the error of CheckChosen: it names the paths.
				return "", toolerr.Newf("The folder of the project %q leads to another place than the one that the owner has chosen, so nothing changed. Only the owner can choose it again: gemfingers open FOLDER.", name)
			}
			save := func(folder string) (string, error) { return folder, settings.ReopenProject(folder) }
			if _, err := a.turnTo(folder, folder, save); err != nil {
				return "", err
			}
			return "The server switches to the project " + name + " now. This takes a few seconds, and the running commands end. Then call workspace_context again: the files, rules, plan, and role of the old project do not count any more.", nil
		},
	}
}

// waitForSwitch keeps a call from the wrong project. After a switch has begun, this is
// still the old one. And after it, a chat that did not ask for it, because the owner
// switched, first gets to know the new one: a command has no path that would stop it.
func (a *about) waitForSwitch(next mcp.MethodHandler) mcp.MethodHandler {
	refuse := func(text string) (mcp.Result, error) {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "Nothing happened: " + text}}}, nil
	}
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.GetParams().(*mcp.CallToolParamsRaw)
		if !ok {
			return next(ctx, method, req)
		}
		var in struct{ Project string }
		about := call.Name == "workspace_context"
		if about {
			_ = json.Unmarshal(call.Arguments, &in) // The tool itself says what is wrong.
		}
		a.turn.mu.Lock()
		to, moved := a.turn.to, a.turn.moved
		a.turn.mu.Unlock()
		switch {
		case to != "" && in.Project == "":
			return refuse("the server is switching to another project. Call workspace_context in a few seconds. After it, send this call again only if it is for the new project.")
		case moved && !about:
			_, now := a.projects()
			return refuse("the project is " + instance.OneLine(a.nameOf(now)) + " now. Call workspace_context first. After it, send this call again only if it is for this project.")
		}
		result, err := next(ctx, method, req)
		if answer, ok := result.(*mcp.CallToolResult); moved && about && err == nil && ok && !answer.IsError {
			a.turn.mu.Lock()
			a.turn.moved = false
			a.turn.mu.Unlock()
		}
		return result, err
	}
}
