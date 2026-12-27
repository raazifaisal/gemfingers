package gitpush

import (
	"context"
	"regexp"
	"strings"

	"gemfingers/internal/toolerr"
)

// Address is where a push goes in the end: https://HOST/PATH, and nothing else in
// it. Only Final makes one. The approval of the owner is for exactly this text.
type Address string

// Name is the address for people and for Gemini: github.com/alice/demo.git
func (a Address) Name() string { return strings.TrimPrefix(string(a), "https://") }

// maxAddress is what a person can still read in a request.
const maxAddress = 200

var (
	// plainAddress has a dot in the host, so a name of the local network is no host here.
	plainAddress = regexp.MustCompile(`^https://[a-z0-9-]+(?:\.[a-z0-9-]+)+(?:/[A-Za-z0-9._~-]+)+$`)
	overSSH      = regexp.MustCompile(`^(?:ssh|git\+ssh|ssh\+git)://|^[^/:]+:(?:[^:/]|/[^/]|$)`) // Also git@host:path
)

// Final returns the address behind raw, which is the url or the pushurl of a remote
// in the project. It applies the insteadOf (and without a pushurl the pushInsteadOf)
// of the owner once, as Git does: the longest start wins. Nothing applies them again.
// The error is a toolerr for Gemini and says why there is no push to this address:
// ssh, http, a path, a user or a password or a port in it, letters that a person
// can misread.
func (s *Store) Final(ctx context.Context, raw string, isPushURL bool) (Address, error) {
	rules, err := s.ownerSettings(ctx)
	if err != nil {
		return "", err
	}
	return final(raw, isPushURL, rules)
}

func final(raw string, isPushURL bool, rules []setting) (Address, error) {
	address, changed := raw, false
	if !isPushURL {
		address, changed = instead(raw, ".pushinsteadof", rules)
	}
	if !changed {
		address, changed = instead(raw, ".insteadof", rules)
	}
	if isPlainAddress(address) || local != "" && strings.HasPrefix(address, local) {
		return Address(address), nil
	}
	// The texts never repeat an address: there can be a login in it.
	why := "it must be like https://github.com/user/project.git, with the host in small letters, without a port, and with plain letters, digits, and . _ ~ - only"
	_, rest, found := strings.Cut(address, "://")
	host, _, _ := strings.Cut(rest, "/")
	switch {
	case overSSH.MatchString(address):
		why = "it is an ssh address, and GemFingers pushes only to https addresses"
	case found && strings.Contains(host, "@"):
		why = "there is a user or a password in it, and GemFingers uses the Git login of the owner"
	}
	if changed && !isPlainAddress(raw) {
		changed = false // The remote has a problem of its own, and Gemini can change it.
	}
	if changed {
		return "", toolerr.New("No push: the Git settings of the owner (insteadOf) change the address of this remote, and the result is not possible: " + why + ". Tell the owner.")
	}
	return "", toolerr.New("No push to the address of this remote: " + why + ". Change it with git remote set-url.")
}

// instead replaces the start of an address as alias_url in the remote.c of Git does.
func instead(address, kind string, rules []setting) (result string, changed bool) {
	best, base := -1, ""
	for _, r := range rules {
		to, isURL := strings.CutPrefix(r.key, "url.")
		to, isKind := strings.CutSuffix(to, kind)
		if isURL && isKind && len(r.value) > best && strings.HasPrefix(address, r.value) {
			best, base = len(r.value), to
		}
	}
	if best < 0 {
		return address, false
	}
	return base + address[best:], true
}

func isPlainAddress(address string) bool {
	if len(address) > maxAddress || !plainAddress.MatchString(address) {
		return false
	}
	for i, part := range strings.Split(strings.TrimPrefix(address, "https://"), "/") {
		if part == "." || part == ".." {
			return false
		}
		if i > 0 {
			continue
		}
		for _, label := range strings.Split(part, ".") {
			if label[0] == '-' || label[len(label)-1] == '-' {
				return false
			}
		}
	}
	return true
}
