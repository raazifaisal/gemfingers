package redact

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const pem = "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmU\nAAAAB3NzaC1yc2EAAAADAQ\n-----END OPENSSH PRIVATE KEY-----"

func TestTextRemovesSecrets(t *testing.T) {
	digits := "0123456789abcdefABCDEF0123456789abcdef"
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJyb2xlIjoic2VydmljZV9yb2xlIn0.c2lnbmF0dXJlLXZhbHVl"
	tests := []struct{ name, in, secret string }{
		{"private key", "before\n" + pem + "\nafter", "b3BlbnNzaC1rZXk"},
		{"private key that was cut", pem[:80], "b3BlbnNzaC1rZXk"},
		{"github", "url ghp_" + digits, "ghp_"},
		{"github fine grained", "github_pat_11ABCDEFG0_" + digits, digits},
		{"github server", "ghs_" + digits, digits},
		{"google api", "AIzaSyA-" + digits, digits},
		{"google oauth", "ya29.a0Af_" + digits, digits},
		{"aws id", "id AKIAIOSFODNN7EXAMPLE.", "IOSFODNN7"},
		{"openai", "sk-proj-abc_" + digits, digits},
		{"anthropic", "(sk-ant-api03-" + digits + "-AA)", digits},
		{"slack", "xoxb-123456789012-abcdef", "123456789012"},
		{"npm", "//registry.npmjs.org/:_authToken=npm_" + digits, digits},
		{"npm bare", "npm_" + digits, digits},
		{"vercel", "vcp_" + digits, digits},
		{"supabase", "sbp_" + digits + " sb_secret_" + digits, digits},
		{"jwt", "key " + jwt + " end", "eyJ"},
		{"bearer", "curl -H 'X: Bearer " + digits + "' x", digits},
		{"authorization header", `curl -H "Authorization: Basic dXNlcjpwYXNz" x`, "dXNlcjpwYXNz"},
		{"cookie", "Cookie: sid=abc; theme=dark\nHost: x", "abc"},
		{"env line", "FOO=1\nDB_PASSWORD=hunter2,;&)x\nBAR=2", "hunter2,;&)x"},
		{"env quoted", `export API_KEY="a b\"c" x`, `a b\"c`},
		{"names from S-2", "SUPABASE_KEY=aaa1\nGITHUB_PAT=aaa2\nMYSQL_PWD=aaa3", "aaa"},
		{"url password", "DATABASE_URL=postgres://app:pa:ss@db.example/x", "pa:ss"},
		{"json", `{"user":"me","password": "hun\"ter2","x":1}`, "ter2"},
		{"json bare", `{"pin_token":123456}`, "123456"},
		{"yaml", "password: hunter2\nport: 80", "hunter2"},
		{"camel case", `{"clientSecret":"zzz","accessToken":"zzz"}`, "zzz"},
		{"go", `apiKey := "zzz"`, "zzz"},
		{"ruby", `"secret" => "zzz"`, "zzz"},
		{"flag", "deploy --token zzz --password='zzz' --api-key \"zzz\"", "zzz"},
		{"query", "https://x.example/a?b=1&access_token=zzz", "zzz"},
		{"with line number", "  12: SECRET_KEY = 'zzz'", "zzz"},
		{"multibyte neighbors", "密码 password=秘密zzz 完", "zzz"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Text(tt.in)
			if strings.Contains(got, tt.secret) || !strings.Contains(got, Mark) {
				t.Fatalf("%q -> %q", tt.in, got)
			}
			if again := Text(got); again != got {
				t.Fatalf("second pass changed %q to %q", got, again)
			}
			// The same text as a tool argument, and as JSON inside a JSON string.
			for level, text := 0, tt.in; level < 2; level++ {
				raw, _ := json.Marshal(map[string]string{"Content": text, "Path": "/keep/me"})
				text = string(raw)
				secret, _ := json.Marshal(tt.secret)
				inner := strings.Trim(string(secret), `"`)
				if got := Text(text); strings.Contains(got, inner) || strings.Contains(got, tt.secret) {
					t.Fatalf("level %d: %s -> %s", level, text, got)
				}
			}
		})
	}
}

func TestTextKeepsTheRest(t *testing.T) {
	keep := []string{
		"", "plain text", "max_tokens=4096 token_count: 12 token_type: bearer",
		"primary_key=True public_key: abc sort_key=x KEY=1 monkey=2 keyboard: us",
		"--- PASS: TestLogin (0.00s)\nPASS: 12, FAIL: 0", "PWD=/work OLDPWD=/tmp",
		"internal/auth/token.go:45: func Load() error", "a == b; password == other; x::token::y",
		"token: string, password?: string, secret: null", `{"secret":{"name":"x"},"tokens":[1,2]}`,
		"TOKEN=$(gh auth token) make", "https://example.com:8080/a@b http://[::1]:80/x",
		"class sk-loading-indicator-wrapper-large", "npm_config_update_notifier_setting_is_on",
		"-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----", "Bearer token required",
		strings.Repeat("-", 100), "author=me passenger: 4 pattern=x authorize: yes", "C:\\new\\path = 1",
	}
	for _, in := range keep {
		if got := Text(in); got != in {
			t.Errorf("%q -> %q", in, got)
		}
	}
}

func TestTextKeepsWhatSurroundsASecret(t *testing.T) {
	for in, want := range map[string]string{
		"A=1\nAPI_KEY=abc\nB=2":                        "A=1\nAPI_KEY=" + Mark + "\nB=2",
		`{"Content":"API_KEY=abc\nB=2","Path":"/x"}`:   `{"Content":"API_KEY=` + Mark + `\nB=2","Path":"/x"}`,
		`{"c":"{\"password\": \"a\\\"b\", \"n\": 1}"}`: `{"c":"{\"password\": \"` + Mark + `\", \"n\": 1}"}`,
		"x\n" + pem + "\ny":                            "x\n" + Mark + "\ny",
		`{"u":"/a?b=1\u0026token=abc"}`:                `{"u":"/a?b=1\u0026token=` + Mark + `"}`,
		`say("password: ") or 'b'`:                     `say("password: "` + Mark,
	} {
		if got := Text(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}

// Hostile text must not make the scan slow: every shape here once was a false
// start that could be repeated through the whole text.
func TestTextTimeIsLinear(t *testing.T) {
	for _, part := range []string{"eyJaaaaaaaaaaa-", "sk-", "sk-a1", "--", "a_key=$(", "password=\"", "://a:", "\\", "=\\", "-----BEGIN ", "token: ", "Bearer ", "'"} {
		text := strings.Repeat(part, 1<<20/len(part))
		start := time.Now()
		Text(text)
		took := time.Since(start)
		t.Logf("%-18q %s", part, took)
		if took > 3*time.Second {
			t.Errorf("%q repeated to 1 MB took %s", part, took)
		}
	}
}

func BenchmarkText(b *testing.B) {
	line := `2026-12-25 12:00:00 INFO server: request id=42 path="/api/v1/items" status=200 duration_ms: 12 {"user":"me","ok":true}` + "\n"
	text := strings.Repeat(line, 1<<20/len(line))
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		Text(text)
	}
}

func TestTokens(t *testing.T) {
	for text, want := range map[string]string{
		"key ghp_abcdefghij0123456789 end":               "ghp_abcdefghij0123456789",
		"Authorization: Bearer abcdefghij0123456789":     "abcdefghij0123456789",
		"a Bearer internationalization-of-names is text": "",
		`{"a":"x\nsk-abcdefghij0123456789"}`:             "sk-abcdefghij0123456789",
		"class sk-loading-spinner-with-a-long-name":      "",
	} {
		got := ""
		Tokens(text, func(a, b int) { got += text[a:b] })
		if got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}
