//go:build !windows

package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCommandWithoutInputDoesNotWait(t *testing.T) {
	rt := newTestRuntime(t, 5000)
	begin := time.Now()
	text := mustRunFor(t, rt, "cat; echo ended", CommandOptions{WaitMs: 5000})
	if !strings.Contains(text, "ended") || time.Since(begin) > 3*time.Second {
		t.Fatalf("a command that reads its input waited %s: %s", time.Since(begin), text)
	}
}

func TestInputReachesOnlyCommandsThatAskForIt(t *testing.T) {
	rt := newTestRuntime(t, 500)
	s, answer := rt.Session("s1"), "yes\n"

	id := taskIDIn(t, mustRunFor(t, rt, "read reply; echo got $reply", CommandOptions{NeedsInput: true, WaitMs: 500}))
	if _, err := ManageTask(rt, s, "send_input", id, &answer); err != nil {
		t.Fatal(err)
	}
	if text := mustManage(t, rt, s, "status", id); !strings.Contains(text, "got yes") {
		t.Fatalf("the answer did not arrive: %s", text)
	}

	// Some watch tools stop when their input ends.
	id = taskIDIn(t, mustRunFor(t, rt, "cat; echo stopped", CommandOptions{Daemon: true, WaitMs: 500}))
	if text := mustManage(t, rt, s, "status", id); !strings.Contains(text, "still running") {
		t.Fatalf("a daemon lost its input: %s", text)
	}

	id = taskIDIn(t, mustRunFor(t, rt, "sleep 30", CommandOptions{WaitMs: 500}))
	if _, err := ManageTask(rt, s, "send_input", id, &answer); err == nil || !strings.Contains(err.Error(), "NeedsInput") {
		t.Fatalf("the error must say how to give input: %v", err)
	}
}

func mustRunFor(t *testing.T, rt *Runtime, command string, opt CommandOptions) string {
	t.Helper()
	text, err := RunCommandWith(t.Context(), rt, rt.Session("s1"), command, opt)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func TestInputIsCheckedLikeACommand(t *testing.T) {
	rt := newTestRuntime(t, 500)
	rt.SetWebApproval(true, "/web")
	var reasons, texts []string
	rt.SetChangeHooks(ChangeHooks{
		Before: func(_, reason string) error { reasons = append(reasons, reason); return nil },
		Coming: func(command string) func() { // The checkpoint goes by the whole text of both.
			texts = append(texts, command)
			return func() { texts = append(texts, fmt.Sprint(len(reasons))) }
		},
	})
	s := rt.Session("s1")
	id := taskIDIn(t, mustRunFor(t, rt, "/bin/sh", CommandOptions{NeedsInput: true, WaitMs: 500}))
	bad, good := "git reset --hard\n", "echo fine\n"
	if _, err := ManageTask(rt, s, "send_input", id, &bad); err == nil || !strings.Contains(err.Error(), "Approve once") {
		t.Fatalf("a destructive command went into the shell without an approval: %v", err)
	}
	if _, err := ManageTask(rt, s, "send_input", id, &good); err != nil {
		t.Fatal(err)
	}
	if len(reasons) != 2 || reasons[1] != "send_input: echo fine" {
		t.Fatalf("no checkpoint before the input: %q", reasons)
	}
	if !slices.Equal(texts, []string{"/bin/sh", "1", good, "2"}) {
		t.Fatalf("the hook for the text got %q", texts)
	}
}

func TestRunningCommandsHaveALimit(t *testing.T) {
	rt := newTestRuntime(t, 500)
	for i := 0; i < maxRunning; i++ {
		mustRunFor(t, rt, "sleep 60", CommandOptions{Daemon: true, WaitMs: 500})
	}
	_, err := RunCommandWith(t.Context(), rt, rt.Session("s1"), "echo one more", CommandOptions{WaitMs: 500})
	if err == nil || !strings.Contains(err.Error(), "kill") {
		t.Fatalf("no limit, or no advice: %v", err)
	}
	mustManage(t, rt, rt.Session("s1"), "kill", "s1/task-1")
	if _, err := RunCommandWith(t.Context(), rt, rt.Session("s1"), "true", CommandOptions{WaitMs: 500}); err != nil {
		t.Fatalf("a free place must be usable again: %v", err)
	}
}

// timed calls manage_task and returns its text and how long it took.
func timed(t *testing.T, rt *Runtime, action, id string, data *string) (string, time.Duration) {
	t.Helper()
	begin := time.Now()
	text, err := ManageTask(rt, rt.Session("s1"), action, id, data)
	if err != nil {
		t.Fatal(err)
	}
	return text, time.Since(begin)
}

func TestQuestionsComeBackWithoutTheFullWait(t *testing.T) {
	t.Parallel()
	rt := newTestRuntime(t, 20_000)
	begin := time.Now()
	text := mustRunFor(t, rt, `printf 'Name? '; read a; printf "Hi $a. Age? "; read b; sleep 4; printf 'Sure? '; read c; echo "all: $a $b $c"; exit 3`,
		CommandOptions{NeedsInput: true, WaitMs: 10_000})
	if took := time.Since(begin); !strings.Contains(text, "Name? ") || !strings.Contains(text, "send_input") || took > 4*time.Second {
		t.Fatalf("the first question took %s: %s", took, text)
	}
	id := strings.TrimSuffix(taskIDIn(t, text), "\n")

	ada, age, sure := "Ada\n", "36\n", "yes\n"
	text, took := timed(t, rt, "send_input", id, &ada)
	if !strings.Contains(text, "Hi Ada. Age? ") || strings.Contains(text, "Name?") || took > 4*time.Second {
		t.Fatalf("send_input must return the next question and only that, %s: %s", took, text)
	}
	// Four seconds of silence: send_input does not wait for them, status does.
	text, took = timed(t, rt, "send_input", id, &age)
	if !strings.Contains(text, "nothing new") || took > 4*time.Second {
		t.Fatalf("send_input waited %s: %s", took, text)
	}
	if text, took = timed(t, rt, "status", id, nil); !strings.Contains(text, "Sure? ") || took > 5*time.Second {
		t.Fatalf("status took %s: %s", took, text)
	}
	text, _ = timed(t, rt, "send_input", id, &sure)
	if !strings.Contains(text, "code 3") || !strings.Contains(text, "all: Ada 36 yes") {
		t.Fatalf("the end must come with the last answer: %s", text)
	}
}

// The output is dropped a moment before the task counts as ended. A reply that is
// written in this moment must have the result.
func TestAReplyAtTheMomentOfTheEnd(t *testing.T) {
	t.Parallel()
	rt := newTestRuntime(t, 1500)
	rt.SetChangeHooks(ChangeHooks{After: func(_, _ string) string {
		rt.mu.Lock() // The last step of the end needs this lock, so the moment lasts 2 s.
		time.AfterFunc(2*time.Second, rt.mu.Unlock)
		return ""
	}})
	id := taskIDIn(t, mustRunFor(t, rt, "printf 'Name? '; read a; exit 3", CommandOptions{NeedsInput: true, WaitMs: 500}))
	ada := "Ada\n"
	text, took := timed(t, rt, "send_input", id, &ada)
	if !strings.Contains(text, "code 3") || took < time.Second {
		t.Fatalf("no result after %s: %s", took, text)
	}
}

// Output that came while Gemini was thinking is new, and its pause is over.
func TestStatusReturnsOutputThatIsAlreadyThere(t *testing.T) {
	t.Parallel()
	rt := newTestRuntime(t, 20_000)
	id := taskIDIn(t, mustRunFor(t, rt, "echo one; sleep 2; echo two; sleep 30", CommandOptions{NeedsInput: true, WaitMs: 500}))
	time.Sleep(3 * time.Second)
	if text, took := timed(t, rt, "status", id, nil); !strings.Contains(text, "two") || took > 700*time.Millisecond {
		t.Fatalf("status took %s: %s", took, text)
	}
}

func TestSilenceDoesNotShortenOtherWaits(t *testing.T) {
	t.Parallel()
	rt := newTestRuntime(t, 4000)
	if text := mustRunFor(t, rt, "echo start; sleep 2.5; echo end", CommandOptions{WaitMs: 5000}); !strings.Contains(text, "end\n") {
		t.Fatalf("a normal command came back too early: %s", text)
	}
	id := taskIDIn(t, mustRunFor(t, rt, "echo start; cat; sleep 2.5; echo end", CommandOptions{Daemon: true, WaitMs: 500}))
	line := "typed\n"
	if text, took := timed(t, rt, "send_input", id, &line); text != "Sent input to "+id || took > time.Second {
		t.Fatalf("send_input to a daemon took %s: %s", took, text)
	}
	if _, took := timed(t, rt, "status", id, nil); took < 3*time.Second {
		t.Fatalf("status for a daemon came back after %s", took)
	}
	// Nothing to show, so nothing to return early for.
	begin := time.Now()
	mustRunFor(t, rt, "sleep 30", CommandOptions{NeedsInput: true, WaitMs: 5000})
	if took := time.Since(begin); took < 3*time.Second {
		t.Fatalf("a silent command came back after %s", took)
	}
}

// 200 KB do not fit into a pipe, so the write waits for the program.
func TestInputForAProgramThatDoesNotRead(t *testing.T) {
	t.Parallel()
	rt := newTestRuntime(t, 5000)
	s, text := rt.Session("s1"), strings.Repeat("0123456789", 20_000)
	id := taskIDIn(t, mustRunFor(t, rt, "sleep 7; head -c 200000 | wc -c", CommandOptions{NeedsInput: true, WaitMs: 500}))
	begin := time.Now()
	_, err := ManageTask(rt, s, "send_input", id, &text)
	var sent, all int
	if err == nil || time.Since(begin) > 6*time.Second {
		t.Fatalf("after %s: %v", time.Since(begin), err)
	}
	if _, scanErr := fmt.Sscanf(err.Error(), id+" took only %d of %d bytes", &sent, &all); scanErr != nil || sent == 0 || sent >= all {
		t.Fatalf("the message must say how much arrived: %v", err)
	}
	rest := text[sent:]
	if _, err := ManageTask(rt, s, "send_input", id, &rest); err != nil {
		t.Fatalf("the rest must work when the program reads: %v", err)
	}
	if got := mustManage(t, rt, s, "status", id); !strings.Contains(got, "200000") {
		t.Fatalf("the program did not get every byte once: %s", got)
	}
}

func TestAnswersToSecretQuestionsAreNotStored(t *testing.T) {
	for text, secret := range map[string]bool{
		"Password: ":                                   true,
		"Username: ada\nPassword for 'x':\n":           true,
		"Enter passphrase (empty for no passphrase): ": true,
		"Paste your API token\n> ":                     true,
		"Enter the PIN: ":                              true,
		"One-time code? ":                              true,
		"OPENAI_API_KEY: ":                             true,
		"Password: \nLogged in.\nName? ":               false,
		"Name? ":                                       false,
		"Spinning up\nDecode the file? ":               false,
		"Which keyboard? ":                             false,
		"Process finished with exit code 1\n":          false,
		"src/token.go\n":                               false,
		"token\n$ ":                                    false,
		"~/token-app % ":                               false,
		"":                                             false,
	} {
		if asksSecret([]byte(text)) != secret {
			t.Errorf("%q: %v", text, !secret)
		}
	}

	rt := newTestRuntime(t, 1000)
	var reasons []string
	rt.SetChangeHooks(ChangeHooks{Before: func(_, reason string) error { reasons = append(reasons, reason); return nil }})
	s := rt.Session("s1")
	shell := taskIDIn(t, mustRunFor(t, rt, "/bin/sh", CommandOptions{NeedsInput: true, WaitMs: 500}))
	for _, command := range []string{"echo exit code 1\n", "echo second\n"} {
		if _, err := ManageTask(rt, s, "send_input", shell, &command); err != nil {
			t.Fatal(err)
		}
	}
	if got := reasons[len(reasons)-1]; got != "send_input: echo second" {
		t.Errorf("a command is missing in the log: %q", got)
	}
	mustManage(t, rt, s, "kill", shell)
	reasons = nil
	id := taskIDIn(t, mustRunFor(t, rt, "printf 'Password: '; read a; printf 'Name? '; read b; printf 'Token: '; read c", CommandOptions{NeedsInput: true, WaitMs: 500}))
	for _, answer := range []string{"hunter2zz\n", "Ada\n", "hunter3zz\n"} {
		if _, err := ManageTask(rt, s, "send_input", id, &answer); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(reasons[1:], "|"); strings.Contains(got, "zz") || !strings.Contains(got, "10 bytes") || !strings.Contains(got, "Ada") {
		t.Errorf("the checkpoint reasons are %q", got)
	}
	eventually(t, "the task ends", func() bool { return rt.findTask(s, id).finished() })
	// An answer that comes too late, or with a wrong id, is still a password.
	for _, name := range []string{id, ""} {
		if got := rt.InputForLog(s, name, "hunter2zz"); strings.Contains(got, "hunter") {
			t.Errorf("task %q: %q", name, got)
		}
	}
}

// Saving a checkpoint before an input takes time, and the program can ask its
// question in that time.
func TestQuestionDuringACheckpointIsSeen(t *testing.T) {
	rt := newTestRuntime(t, 1000)
	s := rt.Session("s1")
	id := taskIDIn(t, mustRunFor(t, rt, "echo Hello; until [ -e go ]; do sleep 0.1; done; printf 'Password: '; read a; read b", CommandOptions{NeedsInput: true, WaitMs: 500}))
	var reasons []string
	rt.SetChangeHooks(ChangeHooks{Before: func(_, reason string) error {
		if reasons = append(reasons, reason); len(reasons) > 1 {
			return nil
		}
		task := rt.findTask(s, id)
		if err := os.WriteFile(filepath.Join(rt.Workspace, "go"), nil, 0o600); err != nil {
			return err
		}
		eventually(t, "the question", func() bool {
			task.mu.Lock()
			defer task.mu.Unlock()
			return strings.HasSuffix(string(task.output.last(10)), "Password: ")
		})
		return nil
	}})
	for _, input := range []string{"\n", "hunter2zz\n"} {
		if _, err := ManageTask(rt, s, "send_input", id, &input); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(reasons, "|"); strings.Contains(got, "hunter") || !strings.Contains(got, "10 bytes") {
		t.Errorf("the checkpoint reasons are %q", got)
	}
}
