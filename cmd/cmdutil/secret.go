package cmdutil

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

// ReadSecret reads one secret line. On a terminal it prompts on stderr and does not echo what is
// typed; otherwise it reads the first line of stdin, so a pipe or a file works too.
func (rt *Runtime) ReadSecret(prompt string) (string, error) {
	if rt.InTerminal && rt.ReadPassword != nil {
		fmt.Fprint(rt.Err, prompt)
		secret, err := rt.ReadPassword()
		fmt.Fprintln(rt.Err)
		if err != nil {
			return "", fmt.Errorf("read secret from the terminal: %w", err)
		}
		return strings.TrimSpace(string(secret)), nil
	}

	line, err := rt.Stdin().ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read secret from stdin: %w", err)
	}
	return strings.TrimSpace(line), nil
}
