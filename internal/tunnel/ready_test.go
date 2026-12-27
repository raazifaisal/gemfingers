package tunnel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/i18n"
)

func TestTailscaleIsOff(t *testing.T) {
	i18n.Set("en")
	program := filepath.Join(t.TempDir(), "tailscale")
	for script, want := range map[string]string{
		`echo '{"BackendState":"Running"}'`:                               "",
		`echo '{"BackendState":"Starting"}'`:                              "",
		`echo '{"Self":{}}'`:                                              "", // A version that does not say it.
		`echo '{"BackendState":"Stopped"}'`:                               "switch it on",
		`echo '{"BackendState":"NeedsLogin"}'`:                            "signed out",
		`echo 'failed to connect to local Tailscale service' >&2; exit 1`: "switch it on",
		`exec sleep 20`:                                                   "switch it on",
	} {
		if err := os.WriteFile(program, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := tailscaleReady(program, time.Second); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", script, err)
		}
	}
}
