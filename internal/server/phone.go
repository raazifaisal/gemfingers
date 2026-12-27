package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	goruntime "runtime"
	"strconv"

	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/phone"
	"gemfingers/internal/runtime"
	"gemfingers/internal/tunnel"
)

// phonePage runs the approval page for the phone beside the MCP server. It has a
// port of its own, because Funnel makes everything on the port of the MCP server
// public. A problem with the page never stops the server.
type phonePage struct {
	rt    *runtime.Runtime
	page  *phone.Page
	awake interface {
		Update()
		Stop()
	}
	notify func(runtime.Approval) // Shows on this Mac what waits.
	tail   *tunnel.Tailnet
	say    func(text string)
}

func newPhonePage(rt *runtime.Runtime) *phonePage {
	notifier := phone.NewNotifier()
	notify := func(item runtime.Approval) { notifier.Show(noticeOf(rt, item)) }
	return &phonePage{rt: rt, page: phone.New(rt, screen.print), awake: phone.NewAwake(rt), notify: notify, say: screen.print}
}

// noticeOf is a request in two lines, without secrets.
func noticeOf(rt *runtime.Runtime, item runtime.Approval) (why, command string) {
	return instance.OneLine(rt.Brief(item).Why), instance.OneLine(rt.ForLog(item.Text))
}

// PhoneTailnet is where Tailscale shows the page. program is the path of tailscale.
func PhoneTailnet(program string) *tunnel.Tailnet {
	return &tunnel.Tailnet{Program: program, Port: runtime.PhoneAddressPort, Local: runtime.PhonePort}
}

// off says why there is no page, here and to "gemfingers phone add".
func (p *phonePage) off(reason string) {
	text := i18n.T("phone.off", map[string]any{"reason": reason})
	p.page.Close(text)
	p.say(text)
}

// start does not wait for Tailscale, which can take long. The result ends the
// page and waits for that. It is quick when ctx has ended already, because then
// the page ends beside the server and not after it.
func (p *phonePage) start(ctx context.Context) (stop func()) {
	if p.tail == nil { // A test brings its own.
		if goruntime.GOOS != "darwin" {
			p.off(i18n.T("phone.off_system", nil))
			return func() {}
		}
		p.tail = PhoneTailnet(tunnel.FindTailscale())
	}
	// First the port: when it belongs to somebody else, Tailscale must not lead there.
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p.tail.Local)))
	if err != nil {
		p.off(i18n.T("phone.off_port", map[string]any{"port": p.tail.Local}))
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.run(ctx, ln)
	}()
	return func() {
		cancel()
		<-done
	}
}

func (p *phonePage) run(ctx context.Context, ln net.Listener) {
	srv := &http.Server{
		Handler: p.page.Handler(), ReadHeaderTimeout: headerTime, ReadTimeout: requestTime, WriteTimeout: requestTime,
		IdleTimeout: idleTime, MaxHeaderBytes: maxHeaderBytes,
	}
	go func() { _ = srv.Serve(limitConnections(ln, maxConnections)) }()
	defer func() { _ = srv.Close() }()
	defer func() { _ = p.tail.Close() }()
	host, err := p.tail.Open(ctx)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		p.off(err.Error())
		return
	}
	p.rt.OnRequest(p.notify)
	p.page.Open(host, p.tail.Port)
	p.say(i18n.T("phone.on", map[string]any{"url": p.page.Address()}))
	if text, err := phone.List(); err != nil {
		p.say(err.Error())
	} else if p.page.NewName() {
		p.say(i18n.T("phone.new_name", nil))
	} else if text == i18n.T("phone.none", nil) {
		p.say(i18n.T("phone.first", nil))
	}
	// Only now: while the page is off, the Mac may sleep.
	p.rt.OnLevel(func() { go p.awake.Update() })
	p.awake.Update()
	<-ctx.Done()
	p.rt.StopWaiting() // Before the page: what waits must hear of the stop, and not that he has no phone.
	p.page.Close(i18n.T("phone.off", map[string]any{"reason": i18n.T("phone.off_stopped", nil)}))
	p.awake.Stop()
}

// addPhone answers "gemfingers phone add": with a text, or with the same as JSON
// for a program that draws it.
func (h *remoteHandler) addPhone(name string, asJSON bool) (string, error) {
	if h.phone == nil {
		return "", errors.New(i18n.T("phone.not_running", nil))
	}
	invitation, err := h.phone.page.Add(name)
	if err != nil {
		return "", err
	}
	if asJSON {
		data, err := json.Marshal(invitation)
		return string(data), err
	}
	return invitation.Text(), nil
}
