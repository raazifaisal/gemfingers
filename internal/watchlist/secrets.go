package watchlist

import (
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

// packages holds the folders of installed packages. The keys in there are test
// data and public certificates, and there can be thousands of them.
var packages = map[string]bool{
	".git": true, "node_modules": true, ".venv": true, "venv": true, "site-packages": true, "vendor": true, "__pycache__": true,
}

// secretFiles picks the secret files from what a search saw.
func secretFiles(folders map[string]folder) (names []string) {
	for dir, f := range folders {
		if len(f.secrets) == 0 || slices.ContainsFunc(strings.Split(dir, "/"), func(part string) bool { return packages[part] }) {
			continue
		}
		for _, name := range f.secrets {
			names = append(names, path.Join(dir, name))
		}
	}
	slices.Sort(names)
	return names
}

// SecretFiles lists the files whose name says that they hold secrets. The watch
// sees every name anyway, so this needs no walk of its own. It searches again only
// when the last search is long enough ago, so that many calls cost little.
func (w *Watch) SecretFiles() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if time.Since(w.searched) > 50*w.searchTime {
		if root, err := os.OpenRoot(w.workspace); err == nil {
			w.find(root)
			root.Close()
		}
	}
	return w.secrets
}

// Warn keeps a text for the owner and for the next tool result.
func (w *Watch) Warn(text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tell(text)
}
