package tui

import (
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/setup"
)

func TestFormLayoutAndControls(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	t.Setenv("GEMFINGERS_LANG", "")
	i18n.Set("en")
	m := NewModel(nil)
	view := plain(m.View())
	for _, text := range []string{
		"Configure GemFingers",
		"语言 / Language",
		"中文",
		"English",
		"How others reach this machine",
		"This machine only",
		"Tailscale Funnel",
		"Cloudflare tunnel",
		"Existing public HTTPS",
		"Listen port",
		"Project folder",
		"Save and start",
		"Save only",
		"Cancel",
		"This machine is for local clients only",
		"Listening 127.0.0.1:7676",
	} {
		if !strings.Contains(view, text) {
			t.Fatalf("form missing %q\n%s", text, view)
		}
	}
	if strings.Contains(view, "HTTPS origin that already opens") {
		t.Fatal("local mode should hide the HTTPS field")
	}

	m.Key("left")
	zh := plain(m.View())
	if !strings.Contains(zh, "配置 GemFingers") || !strings.Contains(zh, "只给本机") || !strings.Contains(zh, "保存并启动") {
		t.Fatalf("language switch did not refresh the screen:\n%s", zh)
	}
	m.Key("right")

	m.Key("tab")
	m.Key("right")
	m.Key("right")
	m.Key("right")
	remote := plain(m.View())
	if !strings.Contains(remote, "HTTPS origin that already opens in a browser, without /mcp") {
		t.Fatalf("public mode should show the URL field:\n%s", remote)
	}
	if !strings.Contains(remote, "GemFingers listens on 127.0.0.1:7676") {
		t.Fatalf("public mode guide missing:\n%s", remote)
	}
	for i := 0; i < 4; i++ {
		m.Key("tab")
	}
	m.Key("enter")
	if m.Done() || !strings.Contains(plain(m.View()), "Enter an HTTPS origin that already opens in a browser") {
		t.Fatalf("empty public URL should stay on the form with an error:\n%s", plain(m.View()))
	}

	m.Key("shift+tab")
	for _, r := range "https://space.example.com" {
		m.Key(string(r))
	}
	m.Key("tab")
	m.Key("enter")
	if !m.Done() || m.Result() == nil || !m.Result().Start {
		t.Fatal("save and start should exit ready to serve")
	}
	if m.Result().Config.Connect != "public" || m.Result().Config.PublicBaseURL != "https://space.example.com" {
		t.Fatalf("saved %#v", m.Result().Config)
	}
	if !strings.Contains(m.Result().Path, "config.json") || m.Result().Token == "" {
		t.Fatalf("result path %q token %q", m.Result().Path, m.Result().Token)
	}
}

func TestSaveOnlyShowsDoneScreen(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	i18n.Set("en")
	m := NewModel(nil)
	for i := 0; i < 4; i++ {
		m.Key("tab")
	}
	m.Key("right")
	m.Key("enter")
	view := plain(m.View())
	if m.Done() || !strings.Contains(view, "Start server") || !strings.Contains(view, "Done") || !strings.Contains(view, "Wrote ") {
		t.Fatalf("save only should push the done screen:\n%s", view)
	}
	m.Key("right")
	m.Key("enter")
	if !m.Done() || m.Result() == nil || m.Result().Start {
		t.Fatal("Done should exit without starting")
	}
	if m.Result().Config.Connect != "local" {
		t.Fatalf("connect %s", m.Result().Config.Connect)
	}
}

func TestUnknownCSIDoesNotCancelTheForm(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	i18n.Set("en")
	existing := &config.Config{
		Connect: "local", ListenPort: 7676, HoldMs: 45000,
		Workspace: setup.DefaultWorkspaceText(nil), Language: "en",
	}
	m := NewModel(existing)
	for _, msg := range []tea.Msg{
		tea.FocusMsg{},
		tea.BlurMsg{},
		tea.KeyMsg{Type: tea.KeyF12},
	} {
		next, cmd := m.Update(msg)
		if cmd != nil {
			t.Fatalf("unexpected quit/cmd for non-escape message %T", msg)
		}
		if next.(*Model).Done() {
			t.Fatalf("non-escape message %T cancelled the form", msg)
		}
	}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if !m.Done() || m.Result() != nil {
		t.Fatal("a real escape should still leave the form with nil result")
	}
	if cmd == nil || cmd() != (tea.QuitMsg{}) {
		t.Fatal("escape should trigger tea.Quit")
	}
}

func TestCancelExitsWithoutSaving(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	i18n.Set("en")
	m := NewModel(nil)
	m.Key("ctrl+c")
	if !m.Done() || m.Result() != nil {
		t.Fatal("cancel should exit with no result")
	}
}

func TestUnicodeDisplayWidthAndWrap(t *testing.T) {
	if got := visibleWidth("中文abc"); got != 7 {
		t.Fatalf("expected CJK+ASCII width 7, got %d", got)
	}
	if got := visibleWidth("\033[36m╭──╮\033[0m"); got != 4 {
		t.Fatalf("expected ANSI border width 4, got %d", got)
	}
	if got := visibleWidth("\033[1m语言 / Language\033[0m"); got != 15 {
		t.Fatalf("expected styled bilingual label width 15, got %d", got)
	}

	wrappedURL := wrapPlain("https://very-long-tunnel-subdomain.trycloudflare.com/some/deep/path/to/mcp", 28)
	if len(wrappedURL) < 3 {
		t.Fatalf("expected URL to wrap onto multiple lines, got %v", wrappedURL)
	}
	for _, line := range wrappedURL {
		if w := visibleWidth(line); w > 28 {
			t.Fatalf("wrapped line width %d > 28: %q", w, line)
		}
	}

	wrappedZH := wrapPlain("配置说明：这是一个很长的中文路径 /Users/demo/文档与配置/项目目录，用于验证软换行对齐效果。", 24)
	if len(wrappedZH) < 3 {
		t.Fatalf("expected CJK paragraph to wrap, got %v", wrappedZH)
	}
	for _, line := range wrappedZH {
		if w := visibleWidth(line); w > 24 {
			t.Fatalf("wrapped CJK line width %d > 24: %q", w, line)
		}
	}
}

func TestFieldAndBoxExactAlignment(t *testing.T) {
	longPath := "/Users/demo/中文工作目录/sub-project-very-long-path-exceeding-input-box/src"
	for _, width := range []int{44, 80, 120} {
		for _, focused := range []bool{false, true} {
			for _, cur := range []int{0, len([]rune(longPath)) / 2, len([]rune(longPath))} {
				f := field(longPath, "工作目录路径", cur, focused, width)
				lines := strings.Split(f, "\n")
				if len(lines) != 3 {
					t.Fatalf("field should have 3 lines, got %d:\n%s", len(lines), f)
				}
				for i, line := range lines {
					if got := visibleWidth(line); got != width {
						t.Fatalf("field(width=%d focused=%v cur=%d) line %d visibleWidth=%d != %d\nline=%q\n%s", width, focused, cur, i, got, width, line, f)
					}
				}
			}

			emptyField := field("", "工作目录路径，比如 ~/work", 0, focused, width)
			for i, line := range strings.Split(emptyField, "\n") {
				if got := visibleWidth(line); got != width {
					t.Fatalf("empty field(width=%d focused=%v) line %d visibleWidth=%d != %d\nline=%q", width, focused, i, got, width, line)
				}
			}
		}

		b := box("监听地址 127.0.0.1:7676\n工作区：/Users/测试/很长的路径/project/gemfingers\nGemini 网页端：https://demo.trycloudflare.com", width)
		for i, line := range strings.Split(b, "\n") {
			if got := visibleWidth(line); got != width {
				t.Fatalf("box(width=%d) line %d visibleWidth=%d != %d\nline=%q\n%s", width, i, got, width, line, b)
			}
		}
	}
}

func TestResponsiveWidthAndHeightAdaptation(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	existing := &config.Config{
		Connect: "public", ListenPort: 7676, HoldMs: 45000,
		Workspace: "/Users/demo/工作区/project", PublicBaseURL: "https://space.example.com", Language: "zh",
	}

	assertFits := func(name string, m *Model, width, height int) {
		t.Helper()
		m.SetSize(width, height)
		view := m.View()
		lines := strings.Split(view, "\n")
		if len(lines) > height {
			t.Fatalf("%s (%dx%d): rendered %d lines > %d\n%s", name, width, height, len(lines), height, plain(view))
		}
		for i, line := range lines {
			if got := visibleWidth(line); got > width {
				t.Fatalf("%s (%dx%d): line %d width %d > %d: %q\n%s", name, width, height, i, got, width, plain(line), plain(view))
			}
		}
	}

	// Form -> Validation error -> Done across wide, standard, and narrow terminals.
	sizes := [][2]int{{120, 40}, {80, 24}, {48, 16}}
	for _, sz := range sizes {
		m := NewModel(existing)
		assertFits("form-zh-public-top", m, sz[0], sz[1])

		// Focus buttons/preview (shift+tab wraps from focus 0 to focus 5) so the preview box scrolls into view.
		m.Key("shift+tab")
		assertFits("form-zh-public-bottom", m, sz[0], sz[1])

		// Check box top bar shrinks/grows dynamically with terminal width.
		_, wantContentW := layoutMetrics(sz[0])
		wantTopBar := "┌" + strings.Repeat("─", wantContentW-2) + "┐"
		if !strings.Contains(plain(m.View()), wantTopBar) {
			t.Fatalf("form (%dx%d) missing adaptive preview box width %d:\n%s", sz[0], sz[1], wantContentW, plain(m.View()))
		}

		// Tab back to focus 0 (language) and switch to en.
		m.Key("tab")
		m.Key("down")
		assertFits("form-en-public", m, sz[0], sz[1])
	}

	// Done screen fit check.
	m := NewModel(nil)
	for i := 0; i < 4; i++ {
		m.Key("tab")
	}
	m.Key("right")
	m.Key("enter")
	for _, sz := range sizes {
		assertFits("done-en", m, sz[0], sz[1])
	}
}

func TestShortTerminalScrollingTracksFocus(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	i18n.Set("en")
	m := NewModel(nil)
	m.SetSize(80, 16)

	topView := plain(m.View())
	if !strings.Contains(topView, "Configure GemFingers") || !strings.Contains(topView, "Save and start") {
		t.Fatalf("short terminal must keep header and docked buttons visible:\n%s", topView)
	}
	if !strings.Contains(topView, "▼") {
		t.Fatalf("short terminal should show downward scroll indicator:\n%s", topView)
	}

	// Move to public mode so the URL field appears, then Tab down to URL & buttons.
	m.Key("tab")
	m.Key("right")
	m.Key("right")
	m.Key("right")
	for i := 0; i < 3; i++ {
		m.Key("tab")
	}
	urlView := plain(m.View())
	if !strings.Contains(urlView, "HTTPS origin that already opens in a browser") {
		t.Fatalf("scrolling should keep focused URL field visible:\n%s", urlView)
	}
	if !strings.Contains(urlView, "▲") {
		t.Fatalf("scrolled view should show upward scroll indicator:\n%s", urlView)
	}

	// Press Save with empty public URL -> error should stay visible above buttons.
	m.Key("tab")
	m.Key("enter")
	errView := plain(m.View())
	if !strings.Contains(errView, "Enter an HTTPS origin that already opens in a browser") || !strings.Contains(errView, "Save and start") {
		t.Fatalf("validation error and buttons should both be visible in short viewport:\n%s", errView)
	}
}

func TestBubbleTeaMouseAndChineseInput(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	i18n.Set("en")
	m := NewModel(nil)
	m.SetSize(96, 26)
	_ = m.View()

	findHit := func(zone hitZone, index int) hitBox {
		t.Helper()
		for _, hb := range m.hitBoxes {
			if hb.zone == zone && hb.index == index {
				return hb
			}
		}
		t.Fatalf("missing hitbox for zone=%v index=%d in:\n%s", zone, index, plain(m.View()))
		return hitBox{}
	}

	// Click "中文" radio option.
	zhBox := findHit(zoneLang, 0)
	_, _ = m.Update(tea.MouseMsg{X: zhBox.x0 + 2, Y: zhBox.y0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.language != "zh" {
		t.Fatalf("expected click on 中文 to switch language to zh, got %q", m.language)
	}
	_ = m.View()

	// Click "Cloudflare" mode radio option.
	cfBox := findHit(zoneMode, 2)
	_, _ = m.Update(tea.MouseMsg{X: cfBox.x0 + 2, Y: cfBox.y0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.modeName() != "cloudflare" {
		t.Fatalf("expected click on cloudflare mode, got %q", m.modeName())
	}
	_ = m.View()

	// Click workspace input and type CJK characters (multi-rune IME batch).
	wsBox := findHit(zoneField, 1)
	_, _ = m.Update(tea.MouseMsg{X: wsBox.x0 + 2, Y: wsBox.y0 + 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.focus != 3 {
		t.Fatalf("expected click on workspace field to focus 3, got %d", m.focus)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlU})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/tmp/中文工作区")})
	if got := m.inputs[1].Value(); got != "/tmp/中文工作区" {
		t.Fatalf("unexpected CJK workspace input %q", got)
	}

	// Test mouse wheel down/up scrolling.
	_, _ = m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	_ = m.View()
	if m.scrollTop == 0 {
		t.Fatalf("expected mouse wheel down to scroll viewport")
	}
	_, _ = m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	_ = m.View()

	// Click "Save only" button (button index 1) and check Done screen.
	saveOnlyBox := findHit(zoneButton, 1)
	_, cmd := m.Update(tea.MouseMsg{X: saveOnlyBox.x0 + 1, Y: saveOnlyBox.y0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if cmd != nil || m.Done() {
		t.Fatalf("Save only should push Done screen, not quit")
	}
	doneView := plain(m.View())
	if !strings.Contains(doneView, "启动服务") || !strings.Contains(doneView, "完成") {
		t.Fatalf("expected Chinese Done screen, got:\n%s", doneView)
	}

	// Click "Done" button (index 1) on Done screen to finish.
	doneBtn := findHit(zoneButton, 1)
	_, cmd = m.Update(tea.MouseMsg{X: doneBtn.x0 + 1, Y: doneBtn.y0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !m.Done() || cmd == nil || m.Result() == nil || m.Result().Start {
		t.Fatalf("clicking Done should exit without starting: done=%v result=%#v", m.Done(), m.Result())
	}
}

func TestBubbleTeaEscOnRealPipeDoesNotHang(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	i18n.Set("en")
	m := NewModel(nil)
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if !m.Done() || m.Result() != nil {
		t.Fatalf("Esc on initial form should cancel cleanly")
	}
	if cmd == nil || cmd() != (tea.QuitMsg{}) {
		t.Fatalf("Esc should return tea.Quit cmd")
	}
}

func TestSaveBackslashWorkspaceDoesNotFailJSON(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMFINGERS_HOME", filepath.Join(home, ".gemfingers"))
	t.Setenv("GEMINI_SPACE_HOME", "")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // The same on Windows.
	t.Setenv("USERPROFILE", home)
	i18n.Set("en")

	m := NewModel(nil)
	m.inputs[1].SetValue(`~\Users\Administrator`)
	m.focus = 5
	m.button = 0 // Save and start
	m.syncFocus()
	m.Key("enter")

	if m.errText != "" {
		t.Fatalf("unexpected save error on backslash workspace: %q", m.errText)
	}
	if !m.Done() || m.Result() == nil || !m.Result().Start {
		t.Fatalf("expected Save and start to succeed: done=%v result=%#v", m.Done(), m.Result())
	}
	loaded, err := config.Load()
	if err != nil {
		t.Fatalf("saved config.json failed to reload: %v", err)
	}
	if !strings.Contains(loaded.Workspace, "Administrator") {
		t.Fatalf("reloaded workspace = %q", loaded.Workspace)
	}
}

func TestFormFieldWidthWithCJK(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	i18n.Set("zh")
	m := NewModel(nil)
	m.inputs[1].SetValue("/Users/测试用户/非常长的中文工作目录/子目录一/子目录二/gemfingers-project")
	m.inputs[1].CursorEnd()
	m.focus = 3
	m.syncFocus()

	for _, width := range []int{44, 80, 120} {
		m.SetSize(width, 28)
		view := m.View()
		for i, line := range strings.Split(view, "\n") {
			if got := visibleWidth(line); got > width {
				t.Fatalf("CJK form width=%d line %d overflowed: got %d > %d: %q\n%s", width, i, got, width, plain(line), plain(view))
			}
		}
	}
}

func plain(view string) string {
	var b strings.Builder
	skip := false
	for _, r := range view {
		if r == '\033' {
			skip = true
			continue
		}
		if skip {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				skip = false
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// The form does not ask what commands may reach, so it must not delete it.
func TestSaveKeepsWhatCommandsMayReach(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Workspace, cfg.RemoteConsole = t.TempDir(), true
	cfg.Policy.AllowHosts, cfg.Policy.AllowPorts = []string{"pypi.org"}, []int{5432}
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	m := NewModel(&cfg)
	m.save(false)
	loaded, err := config.Load()
	if err != nil || m.errText != "" || strings.Join(loaded.Reach(), " ") != "allow-hosts=pypi.org allow-ports=5432 remote-console=true" {
		t.Fatalf("the form left %q (%v, %s)", loaded.Reach(), err, m.errText)
	}
}

// The arrows up and down only move, as the line over the form says.
func TestTheArrowsMoveThroughTheForm(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMFINGERS_LANG", "")
	i18n.Set("en")
	defer i18n.Set("en")
	m := NewModel(nil)
	language, mode := m.language, m.mode
	for _, want := range []int{1, 2, 3, 5} { // The field 4 is only for a public address.
		if m.Key("down"); m.focus != want || m.language != language || m.mode != mode {
			t.Fatalf("down: field %d, want %d, language %s, mode %d", m.focus, want, m.language, m.mode)
		}
	}
	for _, want := range []int{3, 2, 1, 0} {
		if m.Key("up"); m.focus != want || m.language != language || m.mode != mode {
			t.Fatalf("up: field %d, want %d, language %s, mode %d", m.focus, want, m.language, m.mode)
		}
	}
}
