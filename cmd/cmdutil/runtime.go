// Package cmdutil holds what every hangar command shares: global options, the admin client,
// output rendering, error reporting and confirmation prompts.
package cmdutil

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/phuslu/log"
	"golang.org/x/term"

	"github.com/anclavehq/hangar/internal/client"
)

const (
	FormatTable = "table"
	FormatJSON  = "json"
)

// Options are the global flags.
type Options struct {
	Server  string
	Token   string
	Output  string
	Yes     bool
	Timeout time.Duration
	CAFile  string
	NoColor bool
}

// IO is where a command reads and writes; tests swap it for buffers. ReadPassword reads a line
// from the terminal on In without echoing it.
type IO struct {
	In           io.Reader
	Out          io.Writer
	Err          io.Writer
	InTerminal   bool
	ErrTerminal  bool
	Getenv       func(string) string
	ReadPassword func() ([]byte, error)
}

func StdIO() IO {
	return IO{
		In:          os.Stdin,
		Out:         os.Stdout,
		Err:         os.Stderr,
		InTerminal:  log.IsTerminal(os.Stdin.Fd()),
		ErrTerminal: log.IsTerminal(os.Stderr.Fd()),
		Getenv:      os.Getenv,
		ReadPassword: func() ([]byte, error) {
			return term.ReadPassword(int(os.Stdin.Fd()))
		},
	}
}

// Runtime is the state of one CLI invocation.
type Runtime struct {
	IO
	Options Options

	stdin       *bufio.Reader
	tokenSource string
}

func NewRuntime(streams IO) *Runtime {
	if streams.Getenv == nil {
		streams.Getenv = func(string) string { return "" }
	}
	return &Runtime{IO: streams}
}

func (rt *Runtime) JSON() bool {
	return rt.Options.Output == FormatJSON
}

// Client builds an admin API client from the global flags.
func (rt *Runtime) Client() (*client.Client, error) {
	c, err := client.New(client.Options{
		Server:  rt.Options.Server,
		Token:   rt.Options.Token,
		Timeout: rt.Options.Timeout,
		CAFile:  rt.Options.CAFile,
	})
	if err != nil {
		return nil, err
	}

	rt.tokenSource = c.TokenSource()
	return c, nil
}

// Stdin is shared by prompts, secrets and `-f -` so buffered input is never lost between them.
func (rt *Runtime) Stdin() *bufio.Reader {
	if rt.stdin == nil {
		rt.stdin = bufio.NewReader(rt.In)
	}
	return rt.stdin
}

// Notice writes a progress or informational line to stderr, never to stdout.
func (rt *Runtime) Notice(format string, args ...any) {
	fmt.Fprintf(rt.Err, format+"\n", args...)
}

func (rt *Runtime) Warn(format string, args ...any) {
	fmt.Fprintf(rt.Err, "%s %s\n", rt.paint(colorYellow, "warning:"), fmt.Sprintf(format, args...))
}

const (
	colorRed    = "31"
	colorYellow = "33"
)

func (rt *Runtime) paint(color, text string) string {
	if !rt.colorEnabled() {
		return text
	}
	return "\x1b[" + color + "m" + text + "\x1b[0m"
}

func (rt *Runtime) colorEnabled() bool {
	return rt.ErrTerminal && !rt.Options.NoColor && rt.Getenv("NO_COLOR") == ""
}
