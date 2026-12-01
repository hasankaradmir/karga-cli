package cli

import (
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/hasankaradmir/karga-sdk/api"
)

func newExecCmd(a *app) *cobra.Command {
	var interactive, tty bool
	cmd := &cobra.Command{
		Use:   "exec <release> <workload> [-- command...]",
		Short: "Run a command in a workload's container (default: an interactive sh)",
		Long: "Run a command in a workload's container (default: an interactive sh).\n\n" +
			"karga exits with the command's exit code; 125 when it could not run the command\n" +
			"(karga-agent unavailable, no such release or workload), 2 for wrong arguments.",
		Example: "  karga exec shop web -- ls /data\n" +
			"  karga exec shop db -it -- psql -U app\n" +
			"  karga exec shop web            # interactive sh",
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error { return a.runExec(cmd, args, interactive, tty) },
	}
	cmd.Flags().BoolVarP(&interactive, "stdin", "i", false, "pass stdin to the command")
	cmd.Flags().BoolVarP(&tty, "tty", "t", false, "allocate a terminal (needs a terminal on stdin)")
	return cmd
}

// runExec runs exec with copies of its flags: with no command, an interactive sh on a terminal.
func (a *app) runExec(cmd *cobra.Command, args []string, interactive, tty bool) error {
	command := args[2:]
	if len(command) == 0 {
		command, interactive, tty = []string{"sh"}, true, true
	}
	opts := api.ExecOptions{Cmd: command, TTY: tty, Stdout: a.stdout, Stderr: a.stderr}
	if interactive {
		opts.Stdin = cmd.InOrStdin()
	}
	if tty {
		restore, err := setupTTY(cmd.InOrStdin(), &opts)
		if err != nil {
			return err
		}
		defer restore()
	}
	code, err := a.backend().Exec(cmd.Context(), api.ExecRequest{Release: args[0], Workload: args[1], ExecOptions: opts})
	return execExit(code, err)
}

// setupTTY puts the terminal on stdin in raw mode and passes its size, and every change of it, in
// opts. The terminal is read from stdin, with or without -i (its keys are the input only with -i).
// restore puts the terminal back.
func setupTTY(stdin io.Reader, opts *api.ExecOptions) (restore func(), err error) {
	in, ok := stdin.(*os.File)
	if !ok || !term.IsTerminal(int(in.Fd())) {
		return nil, usageError{errors.New("-t needs a terminal on stdin; drop -t (and -i) for non-interactive use")}
	}
	fd := int(in.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	sz := termSize(fd)
	opts.Width, opts.Height = sz[0], sz[1]
	resize := make(chan [2]uint, 1)
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	go func() {
		for range winch {
			select {
			case resize <- termSize(fd):
			default:
			}
		}
	}()
	opts.Resize = resize
	return func() { signal.Stop(winch); _ = term.Restore(fd, state) }, nil
}

// termSize is the size of the terminal fd, 80x24 when it cannot be read.
func termSize(fd int) [2]uint {
	w, h, err := term.GetSize(fd)
	if err != nil {
		return [2]uint{80, 24}
	}
	return [2]uint{uint(w), uint(h)}
}

// execExit is exec's result: the command's exit code (at most 255, a process exit status is one
// byte), a usage error as is, any other failure to run it as execFailed (125).
func execExit(code int, err error) error {
	if err != nil && ExitCode(err) != ExitUsage {
		return execFailed{err}
	}
	if err != nil {
		return err
	}
	if code != 0 {
		return &ExitCodeError{Code: min(code, 255)}
	}
	return nil
}
