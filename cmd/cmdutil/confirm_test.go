package cmdutil

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestConfirm(t *testing.T) {
	tests := []struct {
		name       string
		yes        bool
		terminal   bool
		answer     string
		wantErr    error
		wantUsage  bool
		wantPrompt bool
	}{
		{name: "yes flag skips the prompt", yes: true},
		{name: "no terminal refuses", wantUsage: true},
		{name: "terminal answer y", terminal: true, answer: "y\n", wantPrompt: true},
		{name: "terminal answer yes", terminal: true, answer: "YES\n", wantPrompt: true},
		{name: "terminal answer n", terminal: true, answer: "n\n", wantErr: ErrAborted, wantPrompt: true},
		{name: "terminal empty answer", terminal: true, answer: "", wantErr: ErrAborted, wantPrompt: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			rt := NewRuntime(IO{In: strings.NewReader(tt.answer), Out: &stdout, Err: &stderr, InTerminal: tt.terminal})
			rt.Options.Yes = tt.yes

			err := rt.Confirm(`Delete bucket "b"?`)

			var usageErr *UsageError
			switch {
			case tt.wantUsage:
				if !errors.As(err, &usageErr) || !strings.Contains(err.Error(), "--yes") {
					t.Fatalf("err = %v, want a usage error naming --yes", err)
				}
			case !errors.Is(err, tt.wantErr):
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}

			if gotPrompt := strings.Contains(stderr.String(), "[y/N]"); gotPrompt != tt.wantPrompt {
				t.Errorf("prompt shown = %v, want %v (stderr %q)", gotPrompt, tt.wantPrompt, stderr.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing", stdout.String())
			}
		})
	}
}
