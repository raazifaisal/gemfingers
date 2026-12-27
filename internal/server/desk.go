package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"sync"

	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/runtime"
	"gemfingers/internal/touch"
	"gemfingers/internal/trust"
)

// This file lets the owner decide in the app on this computer. The app only sends what
// he chose. For a yes, this server shows the Touch ID question itself, so another program
// that finds the way to it can approve nothing.

// asksTouch is held while the question is on the screen: two of them would only confuse.
var asksTouch sync.Mutex

// request is one thing that waits, with its whole text. The hash is of everything that
// the owner decides about.
func (a *about) request(id string) (instance.Detail, runtime.Approval, error) {
	for _, item := range a.rt.Waiting() {
		if item.ID != id || item.Kind == runtime.KindHost {
			continue
		}
		see := func(text string) string { return trust.Visible([]byte(text)) }
		brief := a.rt.Brief(item)
		d := instance.Detail{ID: id, Kind: item.Kind, Why: see(brief.Why), Reason: see(i18n.Reason(item.Reason)), Folder: see(a.rt.Root()), Text: see(item.Text)}
		for _, step := range brief.Before {
			d.Before = append(d.Before, see(step))
		}
		data, _ := json.Marshal([]string{d.Kind, d.Reason, d.Folder, d.Text})
		sum := sha256.Sum256(data)
		d.Hash = hex.EncodeToString(sum[:])
		return d, item, nil
	}
	return instance.Detail{}, runtime.Approval{}, errors.New(i18n.T("phone.expired", nil))
}

func (a *about) requestJSON(id string) (string, error) {
	d, _, err := a.request(id)
	if err != nil {
		return "", err
	}
	text, err := d.JSON()
	if err == nil && len(text) > instance.MostDetail { // Half of a command is worse than none.
		return "", errors.New(i18n.T("panel.want_long", nil))
	}
	return text, err
}

// decide does what the owner chose about the text with this hash.
func (a *about) decide(args url.Values) (string, error) {
	approve := args.Get("approve") == "1"
	now := func() (runtime.Approval, error) {
		d, item, err := a.request(args.Get("id"))
		if err == nil && d.Hash != args.Get("hash") {
			err = errors.New(i18n.T("panel.want_changed", nil))
		}
		return item, err
	}
	item, err := now()
	if err != nil {
		return "", err
	}
	if approve {
		if err := a.confirm(item); err != nil {
			return "", err
		}
		if item, err = now(); err != nil { // He may have needed a minute.
			return "", err
		}
	}
	waits, err := a.rt.DecideRead(item.ID, item.Reason, approve)
	switch {
	case errors.Is(err, runtime.ErrRequestGone):
		return "", errors.New(i18n.T("phone.expired", nil))
	case errors.Is(err, runtime.ErrRequestChanged):
		return "", errors.New(i18n.T("panel.want_changed", nil))
	case err != nil:
		return "", err
	case !approve:
		return i18n.T("phone.denied", nil), nil
	case waits:
		return i18n.T("phone.approved_now", nil), nil
	}
	return i18n.T("phone.approved", nil), nil
}

// confirm shows the Touch ID question. It names the request without a secret in it.
func (a *about) confirm(item runtime.Approval) error {
	if !asksTouch.TryLock() {
		return errors.New(i18n.T("panel.touch_open", nil))
	}
	defer asksTouch.Unlock()
	ask := a.opt.touch
	if ask == nil {
		ask = touch.Ask
	}
	what := []rune(instance.OneLine(a.rt.ForLog(item.Text)))
	if len(what) > 80 {
		what = append(what[:79], '…')
	}
	switch err := ask(context.Background(), i18n.T("panel.touch_why", map[string]any{"text": string(what)})); {
	case errors.Is(err, touch.ErrNo):
		return errors.New(i18n.T("panel.touch_no", nil))
	case err != nil:
		return errors.New(i18n.T("panel.touch_unable", nil))
	}
	return nil
}
