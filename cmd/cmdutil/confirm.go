package cmdutil

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

// Confirm asks question on the terminal. With --yes it passes; without a terminal it refuses
// so scripts and agents never block on a prompt they cannot answer.
func (rt *Runtime) Confirm(question string) error {
	if rt.Options.Yes {
		return nil
	}

	if !rt.InTerminal {
		return &UsageError{Message: question + " Refusing without --yes: stdin is not a terminal"}
	}

	fmt.Fprintf(rt.Err, "%s [y/N] ", question)

	answer, err := rt.Stdin().ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read confirmation: %w", err)
	}

	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return nil
	default:
		return ErrAborted
	}
}
