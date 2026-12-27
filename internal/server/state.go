package server

import (
	"gemfingers/internal/instance"
	"gemfingers/internal/oauth"
	"gemfingers/internal/runtime"
	"gemfingers/internal/settings"
	"gemfingers/internal/touch"
	"gemfingers/internal/trust"
)

// about is what the owner's commands in another terminal need of this server.
type about struct {
	rt               *runtime.Runtime
	opt              Options
	address, console string
	bearer           *staticBearer
	login            *oauth.Provider // Nil in local mode.
	phone            *phonePage      // Nil when the owner did not switch it on.
	turn             *turning
}

// state is what the panel shows. It asks every 2 seconds.
func (a *about) state() instance.State {
	level, until := a.rt.Level()
	s := instance.State{
		Connect: a.opt.Connect, Workspace: a.rt.Root(), Address: a.address, Console: a.console,
		Level: level.String(), Until: until, Stops: commands(a.rt.StoppedBy(runtime.Look)), StopsBuild: commands(a.rt.StoppedBy(runtime.Build)),
		Running: commands(a.rt.RunningTasks()), Blocked: len(a.rt.BlockedHosts()), Log: a.rt.AuditLog(),
		Waiting: a.requests(), Touch: touch.Works, Switching: a.turn.now() != "",
	}
	s.Served, _ = a.projects()
	for _, step := range a.rt.Steps() {
		s.Steps = append(s.Steps, instance.Step{Start: step.Start, End: step.End, Failed: step.Failed,
			Tool: instance.OneLine(a.rt.ForLog(step.Tool)), Text: instance.OneLine(a.rt.ForLog(step.Text))})
	}
	if !until.IsZero() {
		s.Next = a.rt.AfterLevel().String()
	}
	if set, waiting := trust.Pending(a.rt.Root()); waiting {
		s.Files = len(set.Files)
	}
	if now, err := settings.Load(); err == nil && a.opt.Started.Config.Connect != "" {
		started := a.opt.Started
		if a.opt.BearerToken != "" && a.bearer.gone() {
			started.Cloudflare.BearerToken = "" // The owner has revoked everything.
		}
		s.Changed = started.Changed(now)
	}
	if a.login != nil {
		s.Apps = Apps(a.login)
		if until, open := a.login.PairingOpen(); open {
			s.Pairing, s.Auto = until, a.login.RegistrationOpen()
		}
		s.Approved = a.login.Approved()
		for _, one := range a.login.Asking() {
			s.Asking = append(s.Asking, instance.Asking{ID: one.ID, Code: one.Code, Name: instance.OneLine(one.Name), Host: one.Host, Since: one.Since})
		}
	}
	if a.phone != nil {
		s.Page.Wanted = true
		s.Page.Address, s.Page.Why, s.Page.Ready = a.phone.page.Status()
	}
	return s
}

// Apps lists the connected apps for the panel, also those of a stopped server.
func Apps(login *oauth.Provider) (list instance.Apps) {
	for _, app := range login.Connected() {
		if list.N++; list.N <= instance.MostItems {
			list.First = append(list.First, instance.App{ID: app.ID, Name: instance.OneLine(app.Name), Since: app.Since, Used: app.Used})
		}
	}
	return list
}

// requests is what waits for the owner, without the blocked addresses.
func (a *about) requests() (list instance.Requests) {
	for _, item := range a.rt.Waiting() {
		if item.Kind == runtime.KindHost {
			continue
		}
		if list.N++; list.N <= instance.MostItems {
			// The owner sees the whole text where he approves it. Here nobody needs a
			// secret in it. First all of the text: half of a key is not recognized.
			list.First = append(list.First, instance.Request{ID: item.ID, Kind: item.Kind, Why: instance.OneLine(a.rt.Brief(item).Why), Text: instance.OneLine(a.rt.ForLog(item.Text))})
		}
	}
	return list
}

func commands(tasks []runtime.RunningTask) (list instance.Commands) {
	for _, task := range tasks {
		if list.N++; list.N <= instance.MostCommands {
			list.First = append(list.First, instance.OneLine(task.Command))
		}
	}
	return list
}
