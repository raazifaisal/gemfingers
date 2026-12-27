package server

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"

	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/runtime"
	"gemfingers/internal/web"
)

// serveLevel lets "gemfingers level" and the panel reach a server in local mode,
// which has no login and so no other command from a terminal.
func (h *localHandler) serveLevel() (stop func()) {
	stop, err := instance.ServeControl(func(name string, args url.Values) (string, error) {
		switch name {
		case "state":
			return h.state().JSON()
		case "level":
			return changeLevel(h.rt, args)
		case "open":
			return h.open(args.Get("folder"))
		case "phone-add":
			return "", errors.New(i18n.T("phone.off", map[string]any{"reason": i18n.T("phone.off_local", nil)}))
		}
		return "", errors.New("This server runs in local mode and does not know the command " + strconv.Quote(name) + ".")
	})
	if err != nil {
		fmt.Println(i18n.T("level.no_control", map[string]any{"error": err}))
		return func() {}
	}
	return stop
}

// changeLevel is "gemfingers level". It returns the level as it is afterwards.
func changeLevel(rt *runtime.Runtime, args url.Values) (string, error) {
	name := args.Get("set")
	if name == "" {
		return web.LevelText(rt), nil
	}
	stopped, err := web.SetLevel(rt, name, args.Get("for"))
	text := web.LevelText(rt)
	if stopped > 0 {
		text += "\n" + i18n.T("level.stopped", map[string]any{"n": stopped})
	}
	return text, err
}
