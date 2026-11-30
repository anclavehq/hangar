package replication

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/cmd/cmdutil"
)

func TestReadRemoteSecret(t *testing.T) {
	errTerminal := errors.New("terminal closed")

	tests := []struct {
		name         string
		env          string
		stdin        string
		terminal     bool
		password     string
		passwordErr  error
		want         string
		wantErr      bool
		wantPrompt   bool
		wantPassword bool
	}{
		{name: "environment wins", env: "from-env", stdin: "from-stdin\n", terminal: true, want: "from-env"},
		{name: "piped stdin is read as a line", stdin: "  piped-secret  \nnext line\n", want: "piped-secret"},
		{name: "piped stdin without a newline", stdin: "piped-secret", want: "piped-secret"},
		{name: "empty stdin is refused", stdin: "", wantErr: true},
		{name: "terminal reads without echo", stdin: "must-not-be-read\n", terminal: true, password: "typed-secret", want: "typed-secret", wantPrompt: true, wantPassword: true},
		{name: "terminal with nothing typed is refused", terminal: true, wantErr: true, wantPrompt: true, wantPassword: true},
		{name: "terminal read failure", terminal: true, passwordErr: errTerminal, wantErr: true, wantPrompt: true, wantPassword: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			passwordRead := false

			rt := cmdutil.NewRuntime(cmdutil.IO{
				In:         strings.NewReader(tt.stdin),
				Out:        &stdout,
				Err:        &stderr,
				InTerminal: tt.terminal,
				Getenv: func(name string) string {
					if name == remoteSecretEnv {
						return tt.env
					}
					return ""
				},
				ReadPassword: func() ([]byte, error) {
					passwordRead = true
					return []byte(tt.password), tt.passwordErr
				},
			})

			got, err := readRemoteSecret(rt)

			if tt.wantErr != (err != nil) {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if tt.passwordErr != nil && !errors.Is(err, tt.passwordErr) {
				t.Errorf("err = %v, want it to wrap %v", err, tt.passwordErr)
			}
			if got != tt.want {
				t.Errorf("secret = %q, want %q", got, tt.want)
			}
			if passwordRead != tt.wantPassword {
				t.Errorf("password read = %v, want %v", passwordRead, tt.wantPassword)
			}
			if gotPrompt := strings.Contains(stderr.String(), "Target secret key:"); gotPrompt != tt.wantPrompt {
				t.Errorf("prompt shown = %v, want %v (stderr %q)", gotPrompt, tt.wantPrompt, stderr.String())
			}
			if tt.want != "" && strings.Contains(stdout.String()+stderr.String(), tt.want) {
				t.Errorf("secret echoed: stdout %q stderr %q", stdout.String(), stderr.String())
			}
		})
	}
}
