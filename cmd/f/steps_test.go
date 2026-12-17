package main

import (
	"strings"
	"testing"
	"time"

	"github.com/seanturner026/f/internal/feature"
)

func TestLogTail(t *testing.T) {
	t.Parallel()
	log := "\x1b[32mok\x1b[0m\r\nDownloading 10%\rDownloading 100%\r\n^D\x08\x08"
	if got, want := logTail(log, 10, 1000), "ok\nDownloading 100%"; got != want {
		t.Errorf("logTail = %q, want %q", got, want)
	}
	long := strings.Repeat("line\n", 5)
	if got := logTail(long, 2, 1000); got != "[…earlier output cut]\nline\nline" {
		t.Errorf("cut to 2 lines: %q", got)
	}
}

func TestStepNote(t *testing.T) {
	t.Parallel()
	st := feature.Step{ID: 3, Dir: "sparse", Cmd: "kubectl get pods -n b", EditedFrom: "kubectl get pods -n a"}
	note := stepNote(st, feature.StepRun{Exit: 1, Duration: 2 * time.Second, Log: "/x/3.log"}, "boom\n")
	for _, want := range []string{"step 3 in sparse: exit 1 after 2s", "you queued: `kubectl get pods -n a`", "$ kubectl get pods -n b\n```\nboom\n```", "Full output: /x/3.log"} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks %q:\n%s", want, note)
		}
	}
}
