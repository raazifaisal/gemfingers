package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"golang.org/x/term"

	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/phone"
	"gemfingers/internal/qr"
	"gemfingers/internal/server"
	"gemfingers/internal/tunnel"
)

const phoneUsage = `Usage: gemfingers phone add [NAME]
       gemfingers phone list
       gemfingers phone remove NAME

Decides which phones may approve what Gemini asks for, on a page that opens only in
your own Tailscale network. Each approval needs Face ID.

  add     Shows a QR code for the camera of the phone, and an address and a code to
          type. They work for 10 minutes and once. The server must run.
  list    Names the phones that can approve.
  remove  Takes this right from a phone at once, also when the server is stopped.

Switch the page on first, and start the server again after that:
  gemfingers config set approval-page=tailnet
`

// findTailscale is replaced in tests: the real program changes what this computer
// shows to others.
var findTailscale = tunnel.FindTailscale

func runPhone(args []string, out, errOut io.Writer) int {
	action, name := "", ""
	if len(args) > 0 {
		action, name = args[0], strings.Join(args[1:], " ")
	}
	var text string
	var err error
	switch {
	case action == "-h" || action == "--help" || action == "-help":
		fmt.Fprint(errOut, phoneUsage)
		return 0
	case strings.HasPrefix(name, "-"):
		fmt.Fprint(errOut, phoneUsage)
		return 2
	case action == "add":
		text, err = invitePhone(name, screenWidth(out))
		if errors.Is(err, instance.ErrNoControl) {
			err = errors.New(i18n.T("phone.not_running", nil))
		}
	case action == "list" && name == "":
		text, err = phone.List()
	case action == "remove" && name != "":
		text, err = phone.Remove(name)
	default:
		fmt.Fprint(errOut, phoneUsage)
		return 2
	}
	return tell(out, errOut, text, err)
}

// invitePhone asks the server for one more phone. With a screen that is wide
// enough, the text has a QR code. Width 0 means a file or a pipe.
func invitePhone(name string, width int) (string, error) {
	text, err := instance.Control("phone-add", url.Values{"name": {name}, "json": {"1"}})
	if err != nil {
		return "", err
	}
	var invitation phone.Invitation
	if json.Unmarshal([]byte(text), &invitation) != nil {
		return text, nil // A server of an older version answers with the text.
	}
	lines, need, err := qr.Lines(invitation.Link(), 4)
	if err != nil || width < need {
		return invitation.Text(), nil
	}
	return i18n.T("phone.scan", nil) + "\n\n" + strings.Join(lines, "\n") + "\n\n" + i18n.T("phone.scan_next", nil) + "\n\n" +
		i18n.T("phone.scan_else", map[string]any{"url": invitation.URL, "code": invitation.Code, "name": invitation.Name}), nil
}

// screenWidth is the width of the terminal, or 0 when out is not one.
func screenWidth(out io.Writer) int {
	file, ok := out.(*os.File)
	if !ok || !fileIsTerminal(file) {
		return 0
	}
	width, _, err := term.GetSize(int(file.Fd()))
	if err != nil {
		return 0
	}
	return width
}

// hidePhonePage is a part of "config set approval-page=off". The server takes its
// page away when it stops, but not when it crashed.
func hidePhonePage() error { return server.PhoneTailnet(findTailscale()).Remove() }
