package tunnel

import "testing"

func TestNamedTunnelAndURLParsing(t *testing.T) {
	if Named("https://xxxx.trycloudflare.com") || Named("https://www.cloudflare.com") || Named("") {
		t.Fatal("those are not named tunnels")
	}
	if !Named("https://space.example.com") {
		t.Fatal("named host")
	}
	if got := TryCloudflareURL("see https://abc-def.trycloudflare.com/path and terms"); got != "https://abc-def.trycloudflare.com" {
		t.Fatalf("url %s", got)
	}
	if got := TryCloudflareURL("POST https://api.trycloudflare.com/tunnel failed"); got != "" {
		t.Fatalf("api host should be ignored, got %q", got)
	}
	if got := TryCloudflareURL("contacted https://api.trycloudflare.com then assigned https://My-Demo.trycloudflare.com"); got != "https://my-demo.trycloudflare.com" {
		t.Fatalf("expected my-demo host, got %q", got)
	}
	if got := FunnelURLFromText("https://machine.example.ts.net ready"); got != "https://machine.example.ts.net" {
		t.Fatalf("funnel %s", got)
	}
}

func TestOnlyAPublicAddressIsTheFunnelAddress(t *testing.T) {
	const web = `"Web":{"mac.example.ts.net:8444":{},"mac.example.ts.net:443":{},"mac.example.ts.net:8443":{}}`
	for status, want := range map[string]string{
		`{` + web + `,"AllowFunnel":{"mac.example.ts.net:443":true,"mac.example.ts.net:8443":true}}`: "https://mac.example.ts.net",
		`{` + web + `,"AllowFunnel":{"mac.example.ts.net:8443":true}}`:                               "https://mac.example.ts.net:8443",
		`{` + web + `,"AllowFunnel":{"mac.example.ts.net:443":false}}`:                               "",
		`{` + web + `}`: "",
		`{}`:            "",
		`No serve config https://mac.example.ts.net`: "",
	} {
		for range 50 { // The order of a Go map changes from run to run.
			if got := FunnelURLFromStatus([]byte(status)); got != want {
				t.Fatalf("%s: got %q, want %q", status, got, want)
			}
		}
	}
}
