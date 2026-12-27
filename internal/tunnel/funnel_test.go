//go:build darwin || linux

package tunnel

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTheFirstFunnelTellsThePageAndEndsWithTheApp(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	bin := t.TempDir()
	script := "#!/bin/sh\n[ \"$1\" = status ] && { echo ok; exit 0; }\nprintf 'To enable, visit:\\n\\n   https://login.tailscale.com/f/funnel?node=abc\\n'\nexec sleep 30\n"
	if err := os.WriteFile(filepath.Join(bin, "tailscale"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	began := time.Now()
	if url, err := EnableFunnel(ctx, 7676); err == nil || time.Since(began) > 10*time.Second {
		t.Errorf("%q %v after %s", url, err, time.Since(began))
	}

	var told []string
	find := &linkFinder{tell: func(url string) { told = append(told, url) }}
	for _, part := range []string{"visit:\n https://login.tail", "scale.com/f/funnel?no", "de=abc\n", "https://login.tailscale.com/b\n"} {
		_, _ = find.Write([]byte(part))
	}
	if len(told) != 1 || told[0] != "https://login.tailscale.com/f/funnel?node=abc" {
		t.Errorf("%q", told)
	}
}
