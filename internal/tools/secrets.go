package tools

import (
	"os"

	"gemfingers/internal/checkpoint"
	"gemfingers/internal/runtime"
	"gemfingers/internal/secretfile"
	"gemfingers/internal/watchlist"
)

// secretValues are the values of the secret files in the workspace.
func secretValues(rt *runtime.Runtime) *secretfile.Values { return secretfile.For(rt.Workspace) }

// learnSecrets connects the secret values with the places that they come from.
func learnSecrets(rt *runtime.Runtime, store *checkpoint.Store, watch *watchlist.Watch) *secretfile.Values {
	values := secretValues(rt)
	values.SetSources(secretfile.Sources{
		Files: watch.SecretFiles,
		Env: func() map[string]string { // What the owner gives to commands with pass-env.
			env := map[string]string{}
			for _, name := range rt.Policy().PassEnv {
				env[name] = os.Getenv(name)
			}
			return env
		},
		Warn:  watch.Warn,
		Saved: store.Holds,
	})
	return values
}
