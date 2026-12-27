package secretfile

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A value is hidden next to its own name, however a program writes the two.
func TestValueNextToItsName(t *testing.T) {
	v := project(t, map[string]string{".env": "A=1\nMAIL_PASSWORD=winter2025\nZ=1\n"})
	const hidden = "[HIDDEN:MAIL_PASSWORD]"
	for in, want := range map[string]string{
		"2:A=1\n3-MAIL_PASSWORD=winter2025\n4-Z=1":                       "2:A=1\n3-MAIL_PASSWORD=" + hidden + "\n4-Z=1",
		"web/run.sh-3-MAIL_PASSWORD=winter2025":                          "web/run.sh-3-MAIL_PASSWORD=" + hidden,
		"-MAIL_PASSWORD=winter2025\n+MAIL_PASSWORD=winter2025":           "-MAIL_PASSWORD=" + hidden + "\n+MAIL_PASSWORD=" + hidden,
		"process.env.MAIL_PASSWORD = 'winter2025'":                       "process.env.MAIL_PASSWORD = '" + hidden + "'",
		`"MAIL_PASSWORD"=>"winter2025", 'MAIL_PASSWORD' => 'winter2025'`: `"MAIL_PASSWORD"=>"` + hidden + `", 'MAIL_PASSWORD' => '` + hidden + `'`,
		"[MAIL_PASSWORD] => winter2025":                                  "[MAIL_PASSWORD] => " + hidden,
		`[('A', '1'), ('MAIL_PASSWORD', 'winter2025')]`:                  `[('A', '1'), ('MAIL_PASSWORD', '` + hidden + `')]`,
		"\x1b[01;31m\x1b[KMAIL\x1b[m\x1b[K_PASSWORD=winter2025\n":        "\x1b[01;31m\x1b[KMAIL\x1b[m\x1b[K_PASSWORD=" + hidden + "\n",
		"\x1b[31m-MAIL_PASSWORD=\x1b[1mwinter\x1b[m2025\x1b[m\n":         "\x1b[31m-MAIL_PASSWORD=\x1b[1m" + hidden + "\x1b[m\n",
		"\x1b[32mwinter2025\x1b[m, MAIL_PASSWORD, winter2025":            "\x1b[32mwinter2025\x1b[m, MAIL_PASSWORD, winter2025",
		`'A=1\nMAIL_PASSWORD=winter2025\n'`:                              `'A=1\nMAIL_PASSWORD=` + hidden + `\n'`,
		"NO-MAIL=winter2025 PASSWORD=winter2025":                         "NO-MAIL=winter2025 PASSWORD=winter2025",
	} {
		if got := v.Hide(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
	// A name of a command that ends like the one of the owner takes nothing away.
	put(t, v.workspace, ".env.x", "3-MAIL_PASSWORD=x\n")
	v.Refresh()
	if got := v.Hide("3-MAIL_PASSWORD=winter2025"); got != "3-MAIL_PASSWORD="+hidden {
		t.Errorf("beside a longer name: %q", got)
	}
	if got := v.View("/w/x.patch", "-MAIL_PASSWORD=winter2025\n").Text; got != "-MAIL_PASSWORD="+hidden+"\n" {
		t.Errorf("a .patch file shows %q", got)
	}
}

// A program does not always get the text of the file: a shell cuts comments, puts
// in other variables, and takes backslashes away.
func TestValueAsAProgramGetsIt(t *testing.T) {
	v := project(t, map[string]string{".env": "DB_PASSWORD=summer2024 # local only\nDATABASE_URL=postgres://app:${MAIL_PASSWORD}@db.local/shop\nMAIL_PASSWORD=winter2025\n" +
		"ESC_PASSWORD=\"aB3dE5fG\\$7hJ9kL2mN\"\nDOLLAR_PASSWORD=pV7#kLm2$Qx9!tRz4b\nCOPY_PASSWORD=$DB_PASSWORD\nSPACE_PASSWORD=ab\\ cd\\&ef\nELSE_PASSWORD=${NOTHING:-autumn77}\nLATE_PASSWORD=${LAST_PART}-spring\nLAST_PART=march31\n" +
		"RAW_PASSWORD=\"it\\\"s \\$5 june88\"\nONE_PASSWORD='july$x99 #1'\n"})
	for _, value := range []string{
		"DB_PASSWORD=summer2024", "DB_PASSWORD=summer2024 # local only", "DATABASE_URL=postgres://app:winter2025@db.local/shop", "to postgres://app:winter2025@db.local/other",
		"ESC_PASSWORD=aB3dE5fG$7hJ9kL2mN", "ESC_PASSWORD=\"aB3dE5fG\\$7hJ9kL2mN\"", "using aB3dE5fG$7hJ9kL2mN", "DOLLAR_PASSWORD=pV7#kLm2!tRz4b",
		"COPY_PASSWORD=summer2024", "SPACE_PASSWORD=ab cd&ef", "ELSE_PASSWORD=autumn77",
		"LATE_PASSWORD=-spring", "LATE_PASSWORD=march31-spring", `RAW_PASSWORD="it\"s \$5 june88"`, `RAW_PASSWORD=it"s $5 june88`, "ONE_PASSWORD=july$x99 #1",
	} {
		got := v.Hide(value)
		for _, part := range []string{"summer2024", "winter2025", "aB3dE", "kL2mN", "kLm2", "tRz4b", "cd", "autumn", "spring", "june", "july"} {
			if strings.Contains(got, part) {
				t.Errorf("%q shows %q", value, got)
				break
			}
		}
	}
	// Each line doubles the one before it. The file stays small, its values do not.
	raw := "A0=" + strings.Repeat("x", 1000) + "\n"
	for i := range 60 {
		raw += fmt.Sprintf("A%d=$A%d$A%d\n", i+1, i, i)
	}
	began := time.Now()
	size := 0
	pairs, all := pairsOf(Lines, raw)
	for _, p := range pairs {
		size += len(p.value) + len(strings.Join(p.other[:], ""))
	}
	if took := time.Since(began); took > time.Second || size > 4*maxText || !all {
		t.Errorf("%d bytes in %v, all: %v", size, took, all)
	}
}

func TestLongValuesUnderAnyName(t *testing.T) {
	hex := "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	v := project(t, map[string]string{"secrets.yml": "stripe_key: " + hex + "\nproject: 3f2504e0-4f89-11d3-9a0c-0305e82c3301\nwebhook: correcthorsebatterystaple\nsmtp_login: mailer77\nkind: Secret\n"})
	for in, want := range map[string]string{
		"stripe_key: " + hex: "stripe_key: [HIDDEN:stripe_key]",
		"checksum " + hex:    "checksum " + hex,
		`{"project": "3f2504e0-4f89-11d3-9a0c-0305e82c3301"}`: `{"project": "[HIDDEN:project]"}`,
		"webhook: correcthorsebatterystaple":                  "webhook: [HIDDEN:webhook]",
		"smtp_login: mailer77":                                "smtp_login: mailer77", // Not covered, and named in docs/security.md.
	} {
		if got := v.Hide(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}

// A usual state of Terraform has hundreds of long values under one name.
func TestManyLongValuesTakeNoPlaceFromAPassword(t *testing.T) {
	files := map[string]string{"apps/web/.env": "DB_PASSWORD=summer2024\n"}
	for f := range 5 {
		var list []string
		for i := range 900 {
			list = append(list, fmt.Sprintf(`{"arn": "arn:aws:iam::role/service-of-the-shop-%d-%d"}`, f, i))
		}
		files[fmt.Sprintf("%d.tfstate", f)] = "[" + strings.Join(list, ",\n") + "]"
	}
	v := project(t, files)
	if v.left != "" {
		t.Errorf("a warning: %s", v.left)
	}
	if got := v.Hide("DB_PASSWORD=summer2024"); strings.Contains(got, "summer") {
		t.Errorf("%q", got)
	}
	raw := files["0.tfstate"]
	if _, _, err := edit(v, "/w/0.tfstate", raw, "[{", `[{"new": "one"}, {`); err != nil {
		t.Error(err)
	}
}

// What the output of a command hides may not move to a place where it does not.
func TestAValueStaysWhereOutputHidesIt(t *testing.T) {
	v := For(t.TempDir())
	env := "PORT=3000\nDB_PASSWORD=summer2024\nDB_HOST=db.local\nLINK_KEY=" + linkValue + "\n"
	yml := "smtp_login: mailer77\nport: 25\npassword: summer2024\n"
	for _, c := range []struct {
		name, raw, target, replacement string
		ok                             bool
	}{
		{".env", env, "PORT", "x=[HIDDEN:DB_PASSWORD]\nPORT", false},
		{".env", env, "PORT", "[HIDDEN:DB_PASSWORD]\nPORT", false},
		{".env", env, "DB_HOST", "host", false},
		{".env", env, "PORT", "OLD_DB_PASSWORD=[HIDDEN:DB_PASSWORD]\nPORT", true},
		{".env", env, "DB_HOST", "DATABASE_HOST", true},
		{".env", env, "LINK_KEY", "link", true}, // Hidden everywhere.
		{".env", env, "PORT", "port", true},     // Never hidden in output.
		{".env", env, "PORT=[HIDDEN:PORT]", "PORT=1", true},
		{".env", env, "DB_HOST=[HIDDEN:DB_HOST]", "DB_HOST=[HIDDEN:DB_HOST]\n[HIDDEN:DB_PASSWORD]", false},
		{".env", env, "DB_HOST=[HIDDEN:DB_HOST]", "export DB_HOST=\"[HIDDEN:DB_HOST]\" # the host", true},
		{"secrets.yml", yml, "port:", "new: 1\nport:", true},
		{"secrets.yml", yml, "smtp_login", "smtp_user", true},
		{"secrets.yml", yml, "password", "word", false},
	} {
		got, _, err := edit(v, "/w/"+c.name, c.raw, c.target, c.replacement)
		if (err == nil) != c.ok {
			t.Errorf("%q -> %q: %v, %q", c.target, c.replacement, err, got)
		}
		if !c.ok && err != nil && !strings.Contains(err.Error(), "output of a command") {
			t.Errorf("%q -> %q: %v", c.target, c.replacement, err)
		}
	} // Not all values of a long file are known, so a new line at its top says nothing.
	var many strings.Builder
	for i := range maxValues + 5 {
		fmt.Fprintf(&many, "HOST_%d=db%d.local\n", i, i)
	}
	if _, _, err := edit(v, "/w/.env", many.String(), "HOST_0=", "NEW=x1y\nHOST_0="); err != nil {
		t.Error(err)
	}
}

// After "cp .env.example .env" every value of the sample is also in the secret file.
func TestSamplesAndSettingsStayReadable(t *testing.T) {
	const sample = "NODE_ENV=development\nAPP_URL=http://localhost:3000\nAWS_REGION=eu-west-1\nS3_BUCKET=shop-uploads-dev\nMODEL=gpt-4o-mini\n"
	v := project(t, map[string]string{".env": sample + "DB_PASSWORD=summer2024\nPAYMENT_LINK=" + linkValue + "\n"})
	compose := "services:\n  api:\n    environment:\n      AWS_REGION: eu-west-1\n      DB_PASSWORD: summer2024\n      PAYMENT_LINK: " + linkValue + "\n"
	for _, c := range []struct{ name, raw, want string }{
		{".env.example", sample, sample},
		{"docker-compose.yml", compose, strings.NewReplacer("summer2024", "[HIDDEN:DB_PASSWORD]", linkValue, "[HIDDEN:PAYMENT_LINK]").Replace(compose)},
		{".env.copy", sample, "NODE_ENV=[HIDDEN:NODE_ENV]\nAPP_URL=[HIDDEN:APP_URL]\nAWS_REGION=[HIDDEN:AWS_REGION]\nS3_BUCKET=[HIDDEN:S3_BUCKET]\nMODEL=[HIDDEN:MODEL]\n"},
	} {
		if got := v.View(filepath.Join(v.workspace, c.name), c.raw).Text; got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
	if got := v.Hide("AWS_REGION=eu-west-1"); strings.Contains(got, "eu-west") {
		t.Errorf("the output of a command shows %q", got)
	}
}

// Two files with the same name for different values: a placeholder of one must not
// write the value of the other.
func TestAPlaceholderBelongsToOneFile(t *testing.T) {
	files := map[string]string{".env": "API_KEY=main1 # old\nSAME=x\nONE=$SAME\n", ".env.local": "API_KEY=local1\nSAME=x\n"}
	v := project(t, files)
	path := func(name string) string { return filepath.Join(v.workspace, name) }
	main, local := v.View(path(".env"), files[".env"]), v.View(path(".env.local"), files[".env.local"])
	for _, text := range []string{main.Text, "NEW_API_KEY=[HIDDEN:API_KEY]\n"} {
		if signed, err := local.Sign(strings.Split(text, "\n")[0]); err == nil {
			raw, _, _ := v.Real(local, signed)
			t.Errorf("%q was accepted in .env.local and wrote %q", text, raw)
		}
	}
	for _, view := range []View{main, local} {
		signed, err := view.Sign(view.Text)
		if err != nil {
			t.Fatal(err)
		}
		if raw, lost, err := v.Real(view, signed); raw != view.raw || len(lost) > 0 || err != nil {
			t.Errorf("%q came back as %q, lost %v, %v", view.raw, raw, lost, err)
		}
	}
	if !strings.Contains(main.Text, "SAME=[HIDDEN:SAME]\nONE=[HIDDEN:ONE]") {
		t.Errorf("a tag without need: %q", main.Text)
	}
}

// One small file of a command must not make each later result slow.
func TestHostileValuesAreFast(t *testing.T) {
	var start strings.Builder
	for x := uint32(1); start.Len() < 8000; {
		x = x*1664525 + 1013904223
		start.WriteByte('a' + byte(x>>16)%26)
	}
	dull, same := start.String(), strings.Repeat("a", 8000)
	files := map[string]string{}
	for name, value := range map[string]string{".env.dull": dull, ".env.same": same, ".env.mix": strings.Repeat("aaaaaaa1", 1000)} {
		var text strings.Builder
		for i := range 60 {
			fmt.Fprintf(&text, "K%d_TOKEN=%s1a2b3c4d%d\n", i, value, i)
		}
		files[name] = text.String()
	}
	for f := range 4 {
		var text strings.Builder
		for i := range 1000 {
			fmt.Fprintf(&text, "A=zz%d%dq\n", f, i)
		}
		files[fmt.Sprintf(".env.%d", f)] = text.String()
	}
	v := project(t, files)
	for name, text := range map[string]string{
		"dull": strings.Repeat(dull+"-", 9), "same": strings.Repeat(same+"-", 9), "mix": strings.Repeat("aaaaaaa1aaaaaaa2", 4500), "beside": strings.Repeat("A=", 36_000), "names": strings.Repeat("-", 72_000) + "=",
	} {
		began := time.Now()
		v.Hide(text)
		took := time.Since(began)
		t.Logf("%s: %d bytes in %v", name, len(text), took)
		if took > time.Second {
			t.Errorf("%s: %d bytes of output take %v", name, len(text), took)
		}
	}
	if got := v.Hide("x " + dull + "1a2b3c4d7 y"); got != "x [HIDDEN:K7_TOKEN] y" {
		t.Errorf("a whole value: %.200q", got)
	}
	var names strings.Builder
	for i := range 40_000 {
		fmt.Fprintf(&names, "K%dx=[HIDDEN\n", i)
	}
	began := time.Now()
	view := v.View("/x/.env.big", names.String())
	if took := time.Since(began); took > time.Second {
		t.Errorf("a file with 40000 names takes %v", took)
	}
	if view = v.View("/x/.env", "A=1 [HIDDEN:B]\nB=2\nC=3\n# see [HIDDEN:B]\n"); !strings.Contains(view.Text, "B=[HIDDEN:B~") || !strings.Contains(view.Text, "C=[HIDDEN:C]") {
		t.Errorf("a file that has a placeholder: %q", view.Text)
	}
}

func TestADotInAPasswordIsNoHost(t *testing.T) {
	v := project(t, map[string]string{".env": "HOST_PASSWORD='pV7&kLm2?Qx9.tRz4@Wn8c'\nEND_PASSWORD='pV7&kLm2?Wn8c@tRz4.Qx9'\n"})
	for _, value := range []string{"pV7&kLm2?Qx9.tRz4@Wn8c", "pV7&kLm2?Wn8c@tRz4.Qx9"} {
		if got := v.Hide("using " + value); strings.Contains(got, "kLm2") {
			t.Errorf("%q", got)
		}
	}
	for s, want := range map[string]bool{
		"x1@webhook.site": true, "webhook.site/x1": true, "webhook.site:80": true, "a.b.webhook.site?x": true, "x1@93.184.216.34": true, "93.184.216.34:80/x": true, "webhook.site;x1": true, "x.xn--p1ai/a": true, "webhook.site.": true, "x1@0x5d.0xb8.0xd8.0x22/a": true,
		"Qx9.tRz4": false, "tRz4.Qx9@a": false, "x1.y2": false, "abc": false, "4.x2": false,
	} {
		if got := hasHost(s); got != want {
			t.Errorf("hasHost(%q) = %v", s, got)
		}
	}
}

func TestLoginLines(t *testing.T) {
	const git = "3Lc8Zw1Yt6Rn4Bv9Xm2Qk7Jh"
	files := map[string]string{
		".netrc":           "machine a.test login me password blossom\n# machine b.test login me password hunter77\n  # old " + linkValue + "\nmachine c.test\n  login me\n  password sunshine\n",
		".git-credentials": "#https://me:" + git + "@git.test\n",
	}
	v := project(t, files)
	for name, raw := range files {
		view, output := v.View(filepath.Join(v.workspace, name), raw).Text, v.Hide(raw)
		for _, secret := range []string{"blossom", "hunter77", "sunshine", linkValue, git} {
			if strings.Contains(view, secret) || strings.Contains(output, secret) {
				t.Errorf("%s shows %q:\n%s\n%s", name, secret, view, output)
			}
		}
	}
	for _, text := range []string{"a blossom", "the password was changed", "password: blossoms", "new password\nblossoms"} {
		if got := v.Hide(text); got != text {
			t.Errorf("%q became %q", text, got)
		}
	}
	if got := v.Net("password blossom"); got != "password blossom" {
		t.Errorf("a text of the server became %q", got)
	}
}
