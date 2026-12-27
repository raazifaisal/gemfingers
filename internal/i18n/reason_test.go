package i18n_test

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"gemfingers/internal/guard"
	"gemfingers/internal/i18n"
)

func chinese(text string) bool {
	return strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Han, r) })
}

// The texts of the guard and those in the tables must stay the same.
func TestReasonsOfTheGuardAreTranslated(t *testing.T) {
	defer i18n.Set("en")
	project, home := t.TempDir(), t.TempDir()
	for _, command := range []string{
		"git push", "git push --force", "git push origin +main", "git -C sub checkout .", "rm -rf /", "rm -rf .", "rm -rf ..", "rm $X",
		"rm *{1..3}", "mkfs /dev/disk1", "reboot", "cat ~/.ssh/id_rsa", "echo x > Makefile; echo 'x",
	} {
		reason, _ := guard.Judge(command, project, home)
		if i18n.Set("en"); reason != "" && i18n.Reason(reason) != reason {
			t.Errorf("%s: the English text has changed: %q", command, i18n.Reason(reason))
		}
		if i18n.Set("zh"); reason == "" || !chinese(i18n.Reason(reason)) {
			t.Errorf("%s: %q is %q", command, reason, i18n.Reason(reason))
		}
	}
	if reason := guard.JudgeInput("rm x", project, home); !chinese(i18n.Reason(reason)) {
		t.Errorf("input: %q is %q", reason, i18n.Reason(reason))
	}
}

// The other texts are in packages that know this one.
func TestReasonsInTheCodeAreTranslated(t *testing.T) {
	defer i18n.Set("en")
	i18n.Set("zh")
	for file, pattern := range map[string]string{
		"../checkpoint/covers.go": `return "((?:the checkpoints|there is|no checkpoint)[^"]*)"`,
		"../runtime/approve.go":   `reason = "([^"]*)"`,
	} {
		code, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		found := regexp.MustCompile(pattern).FindAllStringSubmatch(string(code), -1)
		if len(found) == 0 {
			t.Errorf("%s has no reason", file)
		}
		for _, one := range found {
			if text := one[1] + "x"; !chinese(i18n.Reason(one[1])) && !chinese(i18n.Reason(text)) {
				t.Errorf("%s: %q is not Chinese", file, one[1])
			}
		}
	}
	for text, want := range map[string]string{
		"git push sends the project to another computer, and no checkpoint can bring back dist, because the project ignores it: only a restore by name does": "git push 会把项目发送到另一台电脑，而且没有检查点能恢复 dist（项目忽略它，只有按名称恢复才行）",
		"git clean can throw away what no checkpoint can bring back: /tmp/{why}, which is outside the project":                                               "git clean 可能丢掉任何检查点都无法恢复的内容: /tmp/{why}（在项目之外）",
		"recursive rm on the whole project folder":                             "递归 rm，目标是 整个项目文件夹",
		"a change of a\nb, which starts programs by itself":                    "修改 a\nb，它会自动启动程序",
		`a draft of the new role "test". The server will enforce: level: look`: `新角色 "test" 的草稿。服务将强制执行: level: look`,
		"something new, and something else":                                    "something new, and something else",
	} {
		if got := i18n.Reason(text); got != want {
			t.Errorf("%q\n is   %q\n want %q", text, got, want)
		}
	}
}
