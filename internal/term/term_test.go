package term_test

import (
	"slices"
	"testing"

	"github.com/seanturner026/f/internal/term"
)

func TestSplit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{name: "typed ahead", in: "j\r", want: []string{"j", "\r"}},
		{name: "an arrow is one key", in: "\033[B", want: []string{"\033[B"}},
		{name: "wheel reports dropped", in: "\033[<65;10;3M\033[<65;10;3Mj\033[A", want: []string{"j", "\033[A"}},
		{name: "a lone escape", in: "\033", want: []string{"\033"}},
		{name: "unicode", in: "é", want: []string{"é"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := term.Split(tt.in); !slices.Equal(got, tt.want) {
				t.Errorf("Split(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
