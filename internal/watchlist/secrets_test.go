package watchlist

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestSecretFilesAreFound(t *testing.T) {
	w, ws := project(t)
	run(t, ws, `mkdir -p apps/web node_modules/x .venv/lib vendor/y conf .git/modules/m
		touch .env .env.example apps/web/.ENV.local server.pem node_modules/x/.env .venv/lib/ca.pem vendor/y/a.key .git/modules/m/credentials
		touch conf/plain.txt; ln -s conf/plain.txt .env.link; mkdir .env.d`)
	want := []string{".env", ".env.link", "apps/web/.ENV.local", "server.pem"}
	if got := w.SecretFiles(); !slices.Equal(got, want) {
		t.Errorf("found %q, not %q", got, want)
	}
	// A new file is found without a look of the watch, and a file that is gone goes.
	run(t, ws, "mv .env x.txt; touch conf/secrets.yaml")
	time.Sleep(50*w.searchTime + time.Millisecond)
	want = []string{".env.link", "apps/web/.ENV.local", "conf/secrets.yaml", "server.pem"}
	if got := w.SecretFiles(); !slices.Equal(got, want) {
		t.Errorf("then %q, not %q", got, want)
	}
	// Right after a search there is no second one, however often somebody asks.
	when := w.searched
	w.searchTime = time.Hour
	if err := os.Remove(filepath.Join(ws, "server.pem")); err != nil {
		t.Fatal(err)
	}
	if got := w.SecretFiles(); !slices.Equal(got, want) || w.searched != when {
		t.Errorf("searched again: %q", got)
	}
}

func TestWarnReachesTheOwnerAndTheNextResult(t *testing.T) {
	w, ws := project(t)
	w.Before(false)
	w.Warn("look here")
	if text := w.After(false); text != "look here" {
		t.Errorf("the next result has %q", text)
	}
	if list := Warnings(ws); len(list) != 1 || list[0].Text != "look here" {
		t.Errorf("warnings: %v", list)
	}
}
