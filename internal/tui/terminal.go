package tui

import (
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"

	tea "github.com/charmbracelet/bubbletea"
)

// keyboard is the input of a screen. When its terminal is gone, the screen must
// end: Bubble Tea goes on without a keyboard, and nobody could stop it.
type keyboard struct {
	*os.File
	gone func()
}

func (k *keyboard) Read(data []byte) (int, error) {
	n, err := k.File.Read(data)
	if err != nil {
		k.gone()
	}
	return n, err
}

// drawsPerSecond is how often a screen looks for something new to draw. Bubble Tea
// does this 60 times a second, also when nothing changes, and each time wakes the
// processor.
const drawsPerSecond = 15

// run shows a screen until it ends. Bubble Tea gives the terminal back after a key,
// SIGTERM and SIGINT. This adds SIGHUP and a terminal that is gone.
func run(screen tea.Model, in *os.File, out io.Writer) (tea.Model, error) {
	var program *tea.Program
	quit := func() { go program.Quit() } // It waits until the screen has time for it.
	program = tea.NewProgram(screen, tea.WithInput(&keyboard{in, quit}), tea.WithOutput(out), tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithFPS(drawsPerSecond))
	ended, hangup := make(chan struct{}), make(chan os.Signal, 1)
	defer close(ended)
	if !signal.Ignored(syscall.SIGHUP) { // As after nohup.
		signal.Notify(hangup, syscall.SIGHUP)
		defer signal.Stop(hangup)
	}
	go func() {
		select {
		case <-hangup:
			quit()
		case <-ended:
		}
	}()
	last, err := program.Run()
	if errors.Is(err, tea.ErrInterrupted) {
		err = nil // SIGINT is the same as Ctrl+C.
	}
	return last, err
}
