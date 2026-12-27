package tui

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// slow is a pretend server that answers the first question at once, and the next
// ones too late.
type slow struct {
	*pretend
	asked int
}

func (s *slow) Look() Report {
	if s.asked++; s.asked > 1 {
		time.Sleep(20 * time.Second)
	}
	return s.report
}

// TestHelperPanel is not a test. It is the panel in the terminal of the tests below.
func TestHelperPanel(t *testing.T) {
	kind := os.Getenv("GEMFINGERS_TEST_PANEL")
	if kind == "" {
		t.Skip("helper for TestTheTerminalAfterThePanel")
	}
	if kind == "ignores SIGHUP" {
		signal.Ignore(syscall.SIGHUP)
	}
	f := pretendServer(t)
	f.report.Server = Stopped
	start, err := RunPanel(&slow{pretend: f}, os.Stdin, os.Stdout)
	fmt.Fprintf(os.Stderr, "start: %v, error: %v\n", start, err)
	os.Exit(0)
}

// window is the side of a terminal that the owner sees.
type window struct {
	fd    int
	mu    sync.Mutex
	drawn strings.Builder
	stop  chan struct{}
	ended chan struct{}
}

// openWindow makes a terminal of its own. program is its other side.
func openWindow(t *testing.T) (w *window, program *os.File) {
	t.Helper()
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skip(err)
	}
	w = &window{fd: fd, stop: make(chan struct{}), ended: make(chan struct{})}
	name := make([]byte, 128)
	for _, call := range []struct{ what, to uintptr }{{unix.TIOCPTYGRANT, 0}, {unix.TIOCPTYUNLK, 0}, {unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name[0]))}} {
		if _, _, err := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), call.what, call.to); err != 0 {
			t.Fatal(err)
		}
	}
	program, err = os.OpenFile(string(name[:bytes.IndexByte(name, 0)]), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.close(); program.Close() })
	if err := unix.IoctlSetWinsize(int(program.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 24, Col: 80}); err != nil {
		t.Fatal(err)
	}
	go w.read()
	return w, program
}

func (w *window) read() {
	defer close(w.ended)
	data := make([]byte, 4096)
	for {
		select {
		case <-w.stop:
			unix.Close(w.fd)
			return
		default:
		}
		ready := []unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN}}
		if n, _ := unix.Poll(ready, 20); n > 0 {
			if n, err := unix.Read(w.fd, data); err == nil && n > 0 {
				w.mu.Lock()
				w.drawn.Write(data[:n])
				w.mu.Unlock()
			}
		}
	}
}

func (w *window) view() string { w.mu.Lock(); defer w.mu.Unlock(); return w.drawn.String() }

func (w *window) press(keys string) { _, _ = unix.Write(w.fd, []byte(keys)) }

func (w *window) close() {
	select {
	case <-w.stop:
	default:
		close(w.stop)
	}
	<-w.ended
}

// modes are the modes of a terminal that are on after this output.
func modes(out string) (on []string) {
	last := map[string]string{"25": "h"} // The cursor.
	for _, m := range regexp.MustCompile(`\x1b\[\?([0-9]+)([hl])`).FindAllStringSubmatch(out, -1) {
		last[m[1]] = m[2]
	}
	for mode, state := range last {
		if (state == "h") != (mode == "25") {
			on = append(on, mode)
		}
	}
	return on
}

func TestTheTerminalAfterThePanel(t *testing.T) {
	if signal.Ignored(syscall.SIGHUP) || signal.Ignored(syscall.SIGINT) {
		t.Skip("the tests were started with nohup")
	}
	send := func(sig syscall.Signal) func(*window, *os.Process) {
		return func(_ *window, panel *os.Process) { _ = panel.Signal(sig) }
	}
	for name, end := range map[string]func(w *window, panel *os.Process){
		"ctrl+c":  func(w *window, _ *os.Process) { w.press("\x03") },
		"SIGHUP":  send(syscall.SIGHUP),
		"SIGTERM": send(syscall.SIGTERM),
		"SIGINT":  send(syscall.SIGINT),
		// The owner has pressed Start, and the server has not answered yet.
		"SIGTERM before a start": func(w *window, panel *os.Process) {
			time.Sleep(lookEvery + 300*time.Millisecond) // Now the slow question is on its way.
			for range 3 {
				w.press("\r")
				time.Sleep(100 * time.Millisecond)
			}
			_ = panel.Signal(syscall.SIGTERM)
		},
		// Nothing sends SIGHUP here, because this is not the terminal of its session.
		"the window is closed": func(w *window, _ *os.Process) { w.close() },
		"ignores SIGHUP":       func(w *window, _ *os.Process) { w.close() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, program := openWindow(t)
			before, err := unix.IoctlGetTermios(int(program.Fd()), unix.TIOCGETA)
			if err != nil {
				t.Fatal(err)
			}
			var said bytes.Buffer
			panel := exec.Command(os.Args[0], "-test.run=^TestHelperPanel$")
			panel.Env = append(os.Environ(), "GEMFINGERS_TEST_PANEL="+name, "TERM=xterm-256color")
			panel.Stdin, panel.Stdout, panel.Stderr = program, program, &said
			if err := panel.Start(); err != nil {
				t.Fatal(err)
			}
			ended := make(chan error, 1)
			go func() { ended <- panel.Wait() }()
			for limit := time.Now().Add(20 * time.Second); !strings.Contains(w.view(), "Start the server"); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(limit) {
					_ = panel.Process.Kill()
					t.Fatalf("no panel: %q %s", w.view(), &said)
				}
			}
			end(w, panel.Process)
			select {
			case err := <-ended:
				if err != nil || said.String() != "start: false, error: <nil>\n" {
					t.Errorf("the panel ended with %v and said %q", err, &said)
				}
			case <-time.After(10 * time.Second):
				_ = panel.Process.Kill()
				t.Fatal("the panel still runs")
			}
			if strings.Contains(name, "window") || strings.Contains(name, "ignores") {
				return // Its terminal is gone.
			}
			after, err := unix.IoctlGetTermios(int(program.Fd()), unix.TIOCGETA)
			if err != nil {
				t.Fatal(err)
			}
			after.Lflag &^= unix.PENDIN // The kernel sets it until the next read.
			if *after != *before {
				t.Errorf("the settings of the terminal are\n%+v and were\n%+v", *after, *before)
			}
			time.Sleep(50 * time.Millisecond) // For the last output.
			if on := modes(w.view()); len(on) > 0 {
				t.Errorf("these modes stay on: %v", on)
			}
		})
	}
}
