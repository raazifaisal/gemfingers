package oauth

import (
	"fmt"
	"regexp"
	"slices"

	"gemfingers/internal/i18n"
)

// Google sends the code to one of three shared hosts. The path names the
// receiver, so the host alone proves nothing: every Google developer has an
// address there, https://oauth-redirect.googleusercontent.com/r/<project>.
// The address of a Gemini custom app belongs to one Google account, as far as
// developers report: /r/user_bound_custom-mcp-<hex>.
//
// Addresses of this computer (http://127.0.0.1/...) are not here on purpose.
// Only the remote modes have a login, and there they belong to somebody else's
// computer. Local mode has no login.
const googleHosts = `^https://oauth-redirect(-sandbox|-test)?\.googleusercontent\.com`

var (
	geminiCallback = regexp.MustCompile(googleHosts + `/(r/user_bound_custom-mcp[\w.~-]*|a/\w[\w.~-]*)$`)
	// ownerCallback is wider, for an address that the owner copied from Gemini.
	// Google changed the form of these addresses once and may do it again.
	ownerCallback = regexp.MustCompile(googleHosts + `/[ra]/\w[\w.~%:@+=/-]*$`)
)

// RedirectAllowed reports whether a callback address has the form that Gemini
// uses. The first approval then pins the exact address.
func RedirectAllowed(address string) bool {
	return len(address) <= maxRedirectBytes && geminiCallback.MatchString(address)
}

// checkRedirectLocked compares the whole callback address of a request with the
// one that belongs to the client.
func (p *Provider) checkRedirectLocked(client Client, address string) error {
	switch {
	case client.Pinned != "" && address == client.Pinned:
		return nil
	case client.Pinned != "":
		p.showRefusedLocked("pair.other_callback", client, address)
		return &Error{"invalid_request", "The callback address is not the one that the owner approved for this client. If Gemini changed its address, the owner must run: gemfingers pair. Then enter the new client ID and secret in Gemini"}
	case !RedirectAllowed(address):
		p.showRefusedLocked("pair.bad_callback", client, address)
		return &Error{"invalid_request", "The callback address does not have the form that Gemini uses. If it is the one that Gemini shows, the owner can allow exactly this address: gemfingers pair --redirect ADDRESS"}
	case !client.Manual && !slices.Contains(client.Redirects, address):
		p.showRefusedLocked("pair.bad_callback", client, address)
		return &Error{"invalid_request", "The callback address is not registered for this client. Remove the custom app in Gemini and add it again"}
	}
	return nil
}

// showRefusedLocked shows the owner a callback address that was refused. The
// address comes from outside, so it is quoted and cut.
func (p *Provider) showRefusedLocked(key string, client Client, address string) {
	if p.problems.Take() {
		p.Print(i18n.T(key, map[string]any{
			"name": client.label(), "address": fmt.Sprintf("%+.300q", address), "pinned": shown(client.Pinned),
		}))
	}
}

// showNotRegisteredLocked tells the owner why an app could not register itself. The
// value comes from outside, so it is quoted and cut.
func (p *Provider) showNotRegisteredLocked(reason, value string) {
	if p.problems.Take() {
		reason = i18n.T(reason, map[string]any{"value": fmt.Sprintf("%+.100q", value)})
		p.Print(i18n.T("pair.not_registered", map[string]any{"reason": reason}))
	}
}

func (p *Provider) showNotRegistered(reason, value string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.showNotRegisteredLocked(reason, value)
}
