package runtime

import (
	"testing"

	"gemfingers/internal/config"
)

func TestRealHomeHidePath(t *testing.T) {
	// On macOS /home is a link, so compare with the resolved name.
	home := Canonical("/home/me")
	cases := []struct {
		ws   string
		want bool
	}{
		{ws: "/work/demo", want: true},
		{ws: "/home/me/proj", want: true},
		{ws: "/home/me", want: false},
		{ws: "/home", want: false},
		{ws: "/", want: false},
	}
	for _, tc := range cases {
		got, ok := realHomeHidePath(tc.ws, home)
		if ok != tc.want || (ok && got != home) {
			t.Fatalf("realHomeHidePath(%q, %q) = %q, %v; want hide=%v", tc.ws, home, got, ok, tc.want)
		}
	}
	if _, ok := realHomeHidePath("/work", ""); ok {
		t.Fatal("empty home should not hide")
	}
	if _, ok := realHomeHidePath("/work", "/"); ok {
		t.Fatal("root should not hide")
	}
}

func TestHomeIsHiddenUnlessThePolicyShowsIt(t *testing.T) {
	t.Setenv("GEMFINGERS_SANDBOX_HIDE_SECRETS", "")
	rt := New(1000, t.TempDir())
	// The startup text copies the old flag into the client config when this is
	// true, and the flag would then override showHome for good.
	if rt.SandboxHideSecrets() {
		t.Fatal("nobody asked for the old flag")
	}
	if !rt.HomeHidden() {
		t.Fatal("the home folder must be hidden by default")
	}
	rt.SetPolicy(config.Policy{ShowHome: true})
	if rt.HomeHidden() {
		t.Fatal("showHome must show the home folder")
	}
	rt.SetSandboxHideSecrets(true)
	if !rt.HomeHidden() || !rt.SandboxHideSecrets() {
		t.Fatal("the old flag must win over showHome")
	}
}
