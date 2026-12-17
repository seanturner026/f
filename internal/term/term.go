// Package term runs f's full-screen views (the runner, the PRs tab): keys read
// one at a time, drawn on the alternate screen.
package term

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Screen is the terminal while a view owns it.
type Screen struct {
	mouse bool
	saved string     // stty settings to restore
	read  sync.Mutex // held by Keys' reader during a read; Suspend takes it
}

// Open takes over the terminal: no echo, keys as they're pressed (a read
// returns after 0.2s without one, so Suspend never waits longer), the
// alternate screen (nothing for a mouse wheel to scroll back through), no
// cursor. With mouse, the screen also takes mouse reports, which Keys drops:
// the wheel does nothing, but neither do clicks on links.
func Open(mouse bool) (*Screen, error) {
	saved, err := Stty("-g")
	if err != nil {
		return nil, fmt.Errorf("terminal: %w", err)
	}
	s := &Screen{mouse: mouse, saved: saved}
	if err := s.enter(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Screen) enter() error {
	if _, err := Stty("-icanon", "-echo", "min", "0", "time", "2"); err != nil {
		return fmt.Errorf("terminal: %w", err)
	}
	modes := "\033[?1049h\033[?25l"
	if s.mouse {
		modes += "\033[?1000h\033[?1006h"
	}
	fmt.Print(modes)
	return nil
}

func (s *Screen) leave() {
	_, _ = Stty(s.saved)
	modes := "\033[?1049l\033[?25h"
	if s.mouse {
		modes = "\033[?1000l\033[?1006l" + modes
	}
	fmt.Print(modes)
}

// Close gives the terminal back as Open found it.
func (s *Screen) Close() { s.leave() }

// Suspend gives the terminal back for a program that needs it (an editor),
// until resume. Keys reads nothing meanwhile.
func (s *Screen) Suspend() (resume func()) {
	s.read.Lock()
	s.leave()
	return func() {
		_ = s.enter()
		s.read.Unlock()
	}
}

// Keys sends key presses until ctx ends or input closes: "j", "\r", "\033[A"
// (an arrow). Mouse reports are dropped.
func (s *Screen) Keys(ctx context.Context) <-chan string {
	keys := make(chan string)
	go func() {
		defer close(keys)
		buf := make([]byte, 256) // a fast wheel sends many reports at once
		for ctx.Err() == nil {
			s.read.Lock()
			n, err := os.Stdin.Read(buf)
			s.read.Unlock()
			if err != nil && !errors.Is(err, io.EOF) { // EOF: no key within 0.2s
				return
			}
			for _, k := range Split(string(buf[:n])) {
				select {
				case keys <- k:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return keys
}

// sequence matches one escape sequence at the start: an arrow or a mouse report.
var sequence = regexp.MustCompile(`^\033\[[0-?]*[ -/]*[@-~]`)

// Split splits one read into key presses: typed ahead, or sent at once (by
// Herdr). An escape sequence is one key; SGR mouse reports are dropped.
func Split(in string) []string {
	var keys []string
	for in != "" {
		if seq := sequence.FindString(in); seq != "" {
			if !strings.HasPrefix(seq, "\033[<") {
				keys = append(keys, seq)
			}
			in = in[len(seq):]
			continue
		}
		r, size := utf8.DecodeRuneInString(in)
		keys = append(keys, string(r))
		in = in[size:]
	}
	return keys
}

// Size is the terminal's rows and columns (0 if unknown).
func Size() (rows, cols int) {
	out, err := Stty("size")
	if err != nil {
		return 0, 0
	}
	r, c, _ := strings.Cut(out, " ")
	rows, _ = strconv.Atoi(r)
	cols, _ = strconv.Atoi(c)
	return rows, cols
}

// Reset undoes the modes a full-screen program turns on, for when it was
// killed and couldn't: keyboard protocols (fzf would read arrows as text like
// "1;1:1B"), mouse reporting, bracketed paste, its screen.
func Reset() {
	fmt.Print("\x1b[<10u\x1b[=0;1u\x1b[>4;0m" + // keyboard protocols
		"\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?1015l" + // mouse
		"\x1b[?2004l\x1b[?1049l\x1b[?25h") // bracketed paste, main screen, cursor
}

// Stty runs stty on this terminal.
func Stty(args ...string) (string, error) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}
