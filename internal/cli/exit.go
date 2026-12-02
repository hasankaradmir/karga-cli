package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hasankaradmir/karga-sdk/api"
)

// Exit codes, documented in USAGE.md: scripts can tell why karga failed.
const (
	ExitFailure     = 1 // any other failure
	ExitUsage       = 2 // wrong arguments or flags
	ExitUnavailable = 3 // karga-agent is not running, does not answer in time, was built with another karga-sdk, or cannot reach its runtime
	ExitNotFound    = 4 // the release, revision or resource does not exist
	ExitConflict    = 5 // another operation holds the release, or it exists already
	ExitUnhealthy   = 6 // karga status: the release is not deployed and healthy
	ExitDetached    = 7 // karga stopped waiting (Ctrl-C); the operation goes on in karga-agent
	// ExitExec is karga exec's own failure (karga-agent unavailable, no such workload): the
	// command's codes, 1 to 7 too, are its own, so karga's are kept apart, as docker run does.
	ExitExec = 125
)

// execFailed is a karga exec that did not run the command (ExitExec).
type execFailed struct{ error }

func (e execFailed) Unwrap() error { return e.error }

// ExitCodeError makes karga exit with Code without printing anything: the command said what it
// had to (a report, or the exec'd command's own output).
type ExitCodeError struct{ Code int }

func (e *ExitCodeError) Error() string { return "exit status " + strconv.Itoa(e.Code) }

// usageError marks wrong arguments or flags.
type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }

// ExitCode is the exit status for err, the error a command returned (0 for nil).
func ExitCode(err error) int {
	var exit *ExitCodeError
	var usage usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.Code
	case errors.As(err, new(execFailed)):
		return ExitExec
	case errors.As(err, &usage), errors.Is(err, api.ErrInvalid): // karga-agent refused the request as given
		return ExitUsage
	case errors.Is(err, api.ErrDetached):
		return ExitDetached
	case errors.Is(err, api.ErrNotRunning), errors.Is(err, api.ErrIncompatible), errors.Is(err, api.ErrDisconnected),
		errors.Is(err, context.DeadlineExceeded), errors.Is(err, api.ErrUnavailable), errors.Is(err, fs.ErrPermission):
		return ExitUnavailable
	case errors.Is(err, api.ErrNotFound):
		return ExitNotFound
	case errors.Is(err, api.ErrConflict):
		return ExitConflict
	}
	return ExitFailure
}

// mayHaveApplied is a timed mutation that timed out (ErrDetached, exit 7); it says how to check.
type mayHaveApplied struct{ error }

func (e mayHaveApplied) Unwrap() error { return e.error }

// Hint is what to do after err, if karga knows ("" otherwise).
func Hint(err error) string {
	var applied mayHaveApplied
	if errors.As(err, &applied) {
		return ""
	}
	switch {
	case errors.Is(err, api.ErrDetached):
		return "karga events <release> -f follows it; karga status <release> shows where it got"
	case errors.Is(err, api.ErrDisconnected):
		return "a change karga-agent was making goes on, or resumes when it starts again: karga events <release> -f follows it"
	case errors.Is(err, api.ErrUnavailable):
		return "karga-agent cannot reach Docker: is the daemon running? (sudo systemctl status docker)"
	case errors.Is(err, fs.ErrPermission):
		return "your user may not use karga-agent's socket: add it to the karga group (sudo usermod -aG karga $USER), then log in again"
	}
	switch api.ReasonOf(err) {
	case api.ReasonLocked:
		return "another operation works on the release: wait for it (karga events <release> -f follows it)"
	case api.ReasonExists:
		return "the release exists: karga upgrade changes it, or install it under another name"
	case api.ReasonPortInUse:
		return "another program or release holds the port: free it, or use another one"
	default: // interrupted, needs-confirmation: karga-agent's message says what to do
		return ""
	}
}

// markUsageErrors makes argument and flag errors of every command usage errors. A group of
// commands (gateway, get, ...) given an unknown one fails: cobra would show its help and exit 0.
func markUsageErrors(root *cobra.Command) {
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })
	markCommand(root)
}

// markCommand makes c and its subcommands report wrong arguments as usage errors; a command that
// only groups others refuses an unknown one and prints its help without one.
func markCommand(c *cobra.Command) {
	if c.HasSubCommands() && !c.Runnable() {
		c.Args = unknownSubcommand
		c.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
	}
	if args := c.Args; args != nil {
		c.Args = func(cmd *cobra.Command, a []string) error {
			if err := args(cmd, a); err != nil {
				return usageError{err}
			}
			return nil
		}
	}
	for _, sub := range c.Commands() {
		markCommand(sub)
	}
}

// unknownSubcommand refuses an argument of a command that only groups others, suggesting the
// subcommands it may mean.
func unknownSubcommand(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	msg := fmt.Sprintf("unknown command %q for %q", args[0], cmd.CommandPath())
	cmd.SuggestionsMinimumDistance = cmp.Or(cmd.SuggestionsMinimumDistance, 2) // cobra's default
	if s := cmd.SuggestionsFor(args[0]); len(s) > 0 {
		msg += "; did you mean " + strings.Join(s, " or ") + "?"
	}
	return usageError{errors.New(msg)}
}
