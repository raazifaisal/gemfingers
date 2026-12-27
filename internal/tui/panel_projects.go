package tui

import (
	"errors"
	"slices"

	tea "github.com/charmbracelet/bubbletea"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
)

// projects are the folders of the list and the place of the present one. A server that
// was started with --workspace can have one that is not on the list.
func (p *Panel) projects() (folders, names []string, now int) {
	present := p.report.State.Workspace
	folders = p.report.Settings.Config.Projects
	if present == "" {
		return folders, config.ProjectNames(folders), -1
	}
	known, ok := config.KnownProject(folders, present)
	if !ok {
		known, folders = present, append(slices.Clone(folders), present)
	}
	return folders, config.ProjectNames(folders), slices.Index(folders, known)
}

func (p *Panel) projectsPage(c *content) {
	if p.report.Server == Unknown || p.busy == "" { // During a switch, the server does not answer for a moment.
		if !p.trouble(c) {
			return
		}
	}
	c.text(c.plain(), tr("projects_about"))
	c.blank()
	folders, names, now := p.projects()
	for i, folder := range folders {
		label := "○ " + short(clean(names[i]), c.w-14)
		if i == now {
			label = c.style().Foreground(colorSelected).Render("●") + label[len("○"):] + "  " + tr("active")
			c.start = i
		} else if p.isServed(folder) {
			label = "●" + label[len("○"):] + "  " + tr("served")
		}
		it := item{key: folder, verb: tr("key_switch"), enter: func() tea.Cmd { return p.pickProject(folder, names[i], nil) }}
		if p.report.Server == Running && !p.isServed(folder) {
			it.verb = tr("key_serve")
		}
		if i == now {
			it.quiet, it.enter = true, func() tea.Cmd {
				p.say(i18n.T("project.already", map[string]any{"name": clean(names[i])}), nil)
				return nil
			}
		} else if c.focus && i == c.pick {
			if p.isServed(folder) {
				c.hot = append(c.hot, hotkey{"x", tr("key_unserve"), func() tea.Cmd {
					out := p.out
					return p.tell(tr("changing"), func() (string, error) { return out.Unserve(folder) })
				}})
				c.row(it, label, "  "+short(clean(folder), c.w-4))
				continue
			}
			c.hot = append(c.hot, hotkey{"x", tr("key_remove"), func() tea.Cmd { p.askRemoveProject(names[i], folder); return nil }})
		}
		c.row(it, label, "  "+short(clean(folder), c.w-4))
	}
	if len(folders) > 0 {
		c.blank()
	}
	c.buttons(item{label: tr("add_folder"), enter: p.addFolder})
}

// isServed reports whether Gemini can choose this folder now.
func (p *Panel) isServed(folder string) bool {
	if p.report.Server != Running {
		return false
	}
	_, ok := config.KnownProject(p.report.State.Served, folder)
	return ok
}

// pickProject serves a folder beside the present one, and the second time it switches.
// Without a server, it asks for the start.
func (p *Panel) pickProject(folder, name string, from *screen) tea.Cmd {
	if p.report.Server != Running || p.isServed(folder) {
		return p.openProject(folder, name, from)
	}
	out := p.out
	return p.do(tr("changing"), func() func() tea.Cmd {
		text, err := out.Serve(folder)
		return func() tea.Cmd {
			if err != nil {
				p.refuse(from, err)
				return nil
			}
			if from != nil {
				p.close(from)
			}
			p.say(text, nil)
			return nil
		}
	})
}

// openProject asks first when the switch ends commands. from is the text field with
// the path, or nil.
func (p *Panel) openProject(folder, name string, from *screen) tea.Cmd {
	out := p.out
	act := func() tea.Cmd {
		return p.do(tr("switching"), func() func() tea.Cmd {
			text, err := out.OpenProject(folder)
			return func() tea.Cmd {
				if err != nil {
					p.refuse(from, err)
					return nil
				}
				if from != nil {
					p.close(from)
				}
				if p.report.Server == Stopped { // One step for "choose" and "start".
					return p.askStart(folder, folder, false)
				}
				p.say(text, nil)
				return nil
			}
		})
	}
	folders, _, now := p.projects()
	if p.report.Server != Running || p.report.State.Running.N == 0 || now >= 0 && folders[now] == folder {
		return act()
	}
	p.confirm(tr("switch_title", "name", clean(name)), p.ends(p.report.State.Running)[1:], tr("switch_yes"), 1, act)
	return nil
}

func (p *Panel) askRemoveProject(name, folder string) {
	p.confirm(tr("off_list_title", "name", clean(name)), []string{tr("off_list_effect")}, tr("remove_yes"), 1, func() tea.Cmd {
		out := p.out
		return p.tell(tr("changing"), func() (string, error) { return out.RemoveProject(folder) })
	})
}

// addFolder opens the folder window, or a text field when there is none.
func (p *Panel) addFolder() tea.Cmd {
	out := p.out
	return p.do(tr("folder_open"), func() func() tea.Cmd {
		folder, err := out.ChooseFolder()
		return func() tea.Cmd {
			switch {
			case errors.Is(err, ErrNothingChosen):
				p.say(tr("folder_none"), nil)
			case err != nil:
				p.field(tr("add_folder"), tr("folder_type"), "", false, func(s *screen, text string) tea.Cmd {
					folder := config.TypedFolder(text)
					if full, err := config.ExpandWorkspace(folder); folder != "" && err == nil {
						folder = full
					}
					return p.pickProject(folder, folder, s)
				})
			default:
				return p.pickProject(folder, config.ProjectNames([]string{folder})[0], nil)
			}
			return nil
		}
	})
}

// checkStart asks what only the system knows, such as whether Tailscale is on, before
// the panel says what a start does.
func (p *Panel) checkStart(then func() tea.Cmd) tea.Cmd {
	if p.report.Settings.Config.Connect != "tailscale" {
		return then()
	}
	out := p.out
	return p.do(tr("checking_start"), func() func() tea.Cmd {
		err := out.CanStart()
		return func() tea.Cmd {
			if err != nil {
				p.say("", err)
				return nil
			}
			return then()
		}
	})
}

// chooseProject is the folder window for the setup form.
func (m *Model) chooseProject() tea.Cmd {
	if m.choosing {
		return nil
	}
	m.choosing, m.errText = true, ""
	choose := m.choose
	return func() tea.Msg {
		folder, err := choose()
		return folderMsg{folder, err}
	}
}

type folderMsg struct {
	folder string
	err    error
}

func (m *Model) chosen(msg folderMsg) {
	m.choosing = false
	switch {
	case msg.err == nil:
		m.inputs[1].SetValue(msg.folder)
		m.inputs[1].CursorEnd()
	case !errors.Is(msg.err, ErrNothingChosen):
		m.errText = i18n.TLang(m.language, "panel.folder_failed", nil)
	}
	m.scrollManual = false
}

// folder is the project folder in the setup form. One that was dragged into the terminal
// can have a backslash before a space.
func (m *Model) folder() string {
	text := m.inputs[1].Value()
	if folder := config.TypedFolder(text); config.IsFolder(folder) {
		return folder
	}
	return text
}
