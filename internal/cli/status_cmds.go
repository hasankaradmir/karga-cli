package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/hasankaradmir/karga-sdk/api"
	"github.com/hasankaradmir/karga-sdk/resource"

	"github.com/hasankaradmir/karga-cli/internal/output"
)

// oomKilled marks, in the health column, a container whose last run hit its memory limit.
const oomKilled = output.OOMKilled

func newStatusCmd(a *app) *cobra.Command {
	var watch bool
	var interval time.Duration
	var count int
	cmd := &cobra.Command{
		Use:   "status <release>",
		Short: "Compare a release's desired state with the runtime",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateStatusFlags(cmd, watch, interval); err != nil {
				return err
			}
			if !watch {
				return a.statusOnce(cmd.Context(), a.backend(), args[0])
			}
			return a.watchStatus(cmd.Context(), a.backend(), args[0], interval, count)
		},
	}
	cmd.Flags().BoolVarP(&watch, "watch", "w", false, "refresh until interrupted")
	cmd.Flags().DurationVar(&interval, "interval", 2*time.Second, "time between refreshes with --watch")
	cmd.Flags().IntVar(&count, "count", 0, "with --watch, stop after this many refreshes (0: until interrupted); exit 6 if the last one is unhealthy")
	return cmd
}

// validateStatusFlags refuses a watch interval that is not positive, and --count without --watch.
func validateStatusFlags(cmd *cobra.Command, watch bool, interval time.Duration) error {
	switch {
	case watch && interval <= 0:
		return usageError{fmt.Errorf("--interval must be positive, got %s", interval)}
	case !watch && cmd.Flags().Changed("count"):
		return usageError{errors.New("--count needs --watch")}
	}
	return nil
}

// statusOnce prints release name's status once; an unhealthy release exits 6.
func (a *app) statusOnce(ctx context.Context, s api.Backend, name string) error {
	rep, err := a.printStatus(ctx, s, name)
	if err != nil {
		return err
	}
	return unhealthyExit(rep)
}

// watchStatus prints release name's status every interval, count times (0: until interrupted);
// what the watch ends on decides its exit code, as for status.
func (a *app) watchStatus(ctx context.Context, s api.Backend, name string, interval time.Duration, count int) error {
	tty := output.IsTerminal(a.stdout)
	var last *api.StatusReport
	err := poll(ctx, interval, func(n int) (bool, error) {
		rep, err := a.statusTick(ctx, s, name, interval, n, tty)
		if err != nil {
			return false, err
		}
		last = rep
		return count > 0 && n >= count, nil
	})
	if err != nil {
		return err
	}
	return unhealthyExit(last)
}

// statusTick is refresh n of a watch: one document per refresh for programs; for people the
// screen cleared and redrawn (tty), or the refreshes one after another.
func (a *app) statusTick(ctx context.Context, s api.Backend, name string, interval time.Duration, n int, tty bool) (*api.StatusReport, error) {
	if a.out().Structured() {
		rep, err := s.Status(ctx, api.ReleaseRequest{Name: name})
		if err != nil {
			return nil, err
		}
		return rep, a.out().WriteStreamed(rep)
	}
	if tty {
		_, _ = io.WriteString(a.stdout, "\x1b[H\x1b[2J") // clear and redraw
	} else if n > 1 {
		_, _ = io.WriteString(a.stdout, "\n")
	}
	_, _ = fmt.Fprintf(a.stdout, "Every %s: karga status %s    %s\n\n", interval, name, time.Now().Format("15:04:05"))
	return a.printStatus(ctx, s, name)
}

// unhealthyExit is exit 6 for an unhealthy release (the report says why); nil for none.
func unhealthyExit(rep *api.StatusReport) error {
	if rep != nil && !rep.Healthy() {
		return &ExitCodeError{Code: ExitUnhealthy}
	}
	return nil
}

func (a *app) printStatus(ctx context.Context, s api.Backend, name string) (*api.StatusReport, error) {
	rep, err := s.Status(ctx, api.ReleaseRequest{Name: name})
	if err != nil {
		return nil, err
	}
	if a.out().Structured() {
		return rep, a.out().Write(rep)
	}
	r := rep.Release
	_, _ = fmt.Fprintf(a.stdout, "Release:  %s\nStatus:   %s\nRevision: %d\nPackage:  %s %s\nUpdated:  %s\n",
		r.Name, a.out().Paint(string(r.Status)), r.CurrentRevision, r.PackageName, r.PackageVersion, when(r.UpdatedAt))
	if rc := rep.Reconcile; rc != nil {
		_, _ = fmt.Fprintf(a.stdout, "Repaired: %s\n", repairedLine(r.Name, r.Paused, rc))
	}
	_, _ = fmt.Fprintln(a.stdout)
	var rows [][]string
	for _, x := range rep.Resources {
		rows = append(rows, statusRow(x))
	}
	if err := a.out().Table("KIND\tNAME\tRUNTIME NAME\tREVISION\tDESIRED\tACTUAL\tRESTARTS\tHEALTH/BACKEND", rows); err != nil {
		return nil, err
	}
	a.printStatusFooter(rep)
	return rep, nil
}

// repairedLine says when release name was last repaired and how, or that it is paused.
func repairedLine(name string, paused bool, rc *api.ReconcileStatus) string {
	if paused {
		return "paused (karga resume " + name + ")"
	}
	if rc.Last.IsZero() {
		return "never needed"
	}
	line := when(rc.Last) + ", " + string(rc.Status)
	if rc.Error != "" {
		line += ": " + output.Printable(rc.Error)
	}
	return line
}

// statusRow is a resource's row of the status table; restarts only for workloads and proxies.
func statusRow(x api.ResourceStatus) []string {
	health := string(x.Health)
	if x.Backend != "" {
		health = "-> " + x.Backend
	}
	if x.OOMKilled {
		health = strings.TrimPrefix(health+", "+oomKilled, ", ")
	}
	restarts := ""
	if x.Kind == resource.KindWorkload || x.Kind == api.KindProxy {
		restarts = strconv.Itoa(x.Restarts)
	}
	return []string{string(x.Kind), x.Name, x.RuntimeName, strconv.Itoa(x.Revision), string(x.Desired), string(x.Actual), restarts, health}
}

// printStatusFooter adds what the table does not show: untracked objects, an operation still
// marked running, and what karga-agent gave up repairing.
func (a *app) printStatusFooter(rep *api.StatusReport) {
	if len(rep.Orphans) > 0 {
		_, _ = fmt.Fprintf(a.stdout, "\nNot tracked by karga: %s\n", strings.Join(rep.Orphans, ", "))
	}
	if rep.Interrupted != "" {
		_, _ = fmt.Fprintf(a.stdout, "\nWARNING: operation still marked running: %s\n", rep.Interrupted)
	}
	if rc := rep.Reconcile; rc != nil && len(rc.GaveUp) > 0 {
		_, _ = fmt.Fprintf(a.stdout, "\nkarga-agent gave up repairing (karga reconcile %s retries):\n", rep.Release.Name)
		for _, what := range slices.Sorted(maps.Keys(rc.GaveUp)) {
			_, _ = fmt.Fprintf(a.stdout, "  %s: %s\n", what, rc.GaveUp[what])
		}
	}
}

func newReconcileCmds(a *app) []*cobra.Command {
	return []*cobra.Command{newReconcileCmd(a), newPauseCmd(a, "pause", "Stop karga-agent from repairing a release (for maintenance)", true),
		newPauseCmd(a, "resume", "Let karga-agent repair a release again", false), newEventsCmd(a)}
}

func newReconcileCmd(a *app) *cobra.Command {
	var emptyVolumes bool
	reconcile := &cobra.Command{
		Use:   "reconcile <release>",
		Short: "Repair a release now: bring what runs back to its current revision",
		Long: "karga-agent does this on its own after container events and every 30 seconds. This runs it now\n" +
			"and forgets earlier failed repairs. It never changes the revision or the values. A Volume missing\n" +
			"in Docker is not created: its files are gone. --empty-volumes creates it, empty; 'karga volume\n" +
			"restore' then puts a backup back.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s := a.backend()
			res, err := s.Reconcile(cmd.Context(), api.ReconcileRequest{Name: args[0], Force: true, EmptyVolumes: emptyVolumes})
			if err != nil {
				return err
			}
			// A repair that failed fails the command (exit 1), after it said what failed.
			failed := slices.ContainsFunc(res.Actions, func(st api.Step) bool { return st.Error != "" })
			if a.out().Structured() {
				if err := a.out().Write(res); err != nil || !failed {
					return err
				}
				return &ExitCodeError{Code: ExitFailure}
			}
			err = a.printReconcile(res)
			if err == nil && failed {
				err = &ExitCodeError{Code: ExitFailure}
			}
			return err
		},
	}
	reconcile.Flags().BoolVar(&emptyVolumes, "empty-volumes", false, "create the release's Volumes missing in Docker, empty")
	return reconcile
}

// printReconcile says what a reconcile did: skipped and why, nothing to repair, or each repair.
func (a *app) printReconcile(res *api.ReconcileResult) error {
	switch {
	case res.Skipped != "":
		_, err := fmt.Fprintf(a.stdout, "Release %q not reconciled: %s\n", res.Release, res.Skipped)
		return err
	case len(res.Actions) == 0:
		_, err := fmt.Fprintf(a.stdout, "Release %q runs as its revision; nothing to repair.\n", res.Release)
		return err
	}
	_, err := fmt.Fprintf(a.stdout, "Release %q repaired:\n", res.Release)
	for _, st := range res.Actions {
		line := fmt.Sprintf("  %s %s %s: %s", st.Action, strings.ToLower(string(st.Kind)), st.Name, st.Status)
		if st.Error != "" {
			line += " (" + output.Printable(st.Error) + ")"
		}
		_, _ = fmt.Fprintln(a.stdout, line)
	}
	return err
}

// newPauseCmd makes pause (paused) or resume.
func newPauseCmd(a *app, use, short string, paused bool) *cobra.Command {
	return &cobra.Command{
		Use:   use + " <release>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s := a.backend()
			set := s.Resume
			if paused {
				set = s.Pause
			}
			if err := set(cmd.Context(), api.ReleaseRequest{Name: args[0]}); err != nil {
				return err
			}
			return a.out().Report(map[string]any{"release": args[0], "paused": paused},
				"Release %q %sd: karga-agent %s repair it.\n", args[0], use, map[bool]string{true: "does not", false: "will"}[paused])
		},
	}
}

func newEventsCmd(a *app) *cobra.Command {
	var limit int
	var follow bool
	events := &cobra.Command{
		Use:   "events [release]",
		Short: "Show what was done to releases, oldest first: commands and karga-agent's repairs",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			s := a.backend()
			ops, err := s.Events(cmd.Context(), api.EventsRequest{Name: name, Limit: limit})
			if err != nil {
				return err
			}
			slices.Reverse(ops) // oldest first, so a followed stream continues below
			if err := a.printEvents(ops, follow); err != nil {
				return err
			}
			if !follow {
				return nil
			}
			return a.followEvents(cmd.Context(), s, name, ops)
		},
	}
	events.Flags().IntVarP(&limit, "limit", "n", 20, "how many of the newest events (logs counts lines with --tail)")
	events.Flags().BoolVarP(&follow, "follow", "f", false, "keep printing new events, and each running one again when it ends")
	return events
}

// printEvents prints ops: one document, or one per operation when followed, for programs; a table
// for people.
func (a *app) printEvents(ops []api.Operation, follow bool) error {
	switch {
	case a.out().Structured() && !follow:
		return a.out().Write(ops)
	case a.out().Structured():
		for _, op := range ops {
			if err := a.out().WriteStreamed(op); err != nil {
				return err
			}
		}
		return nil
	}
	return a.out().Table("TIME\tRELEASE\tOPERATION\tREVISION\tUSER\tSTATUS\tWHAT", eventRows(ops))
}

// followEvents prints what karga-agent's event stream sends after the operations shown (ops):
// each one that begins, and once more each one shown running when it has ended.
func (a *app) followEvents(ctx context.Context, s api.Backend, name string, ops []api.Operation) error {
	shown := map[int64]api.OperationStatus{}
	after := int64(0)
	for _, op := range ops {
		shown[op.ID] = op.Status
		after = max(after, op.ID)
	}
	for _, op := range ops {
		if op.Status == api.OperationRunning {
			after = min(after, op.ID-1)
		}
	}
	return s.WatchEvents(ctx, api.EventsRequest{Name: name, AfterID: after, Limit: api.MaxEvents}, func(op api.Operation) error {
		if st, ok := shown[op.ID]; ok && st == op.Status {
			return nil
		}
		shown[op.ID] = op.Status
		if a.out().Structured() {
			return a.out().WriteStreamed(op)
		}
		for _, row := range eventRows([]api.Operation{op}) {
			_, _ = fmt.Fprintln(a.stdout, strings.Join(row, "  "))
		}
		return nil
	})
}

// poll calls fn (with its turn, from 1), then waits every, until fn is done or fails or ctx ends
// (which is not a failure: Ctrl-C ends a watch).
func poll(ctx context.Context, every time.Duration, fn func(n int) (done bool, err error)) error {
	for n := 1; ; n++ {
		if done, err := fn(n); done || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(every):
		}
	}
}

// eventRows renders operations for karga events; running ones show as such.
func eventRows(ops []api.Operation) [][]string {
	var rows [][]string
	for _, op := range ops {
		what := op.Error
		if what == "" {
			var parts []string
			for _, st := range op.Steps {
				parts = append(parts, st.Action+" "+strings.ToLower(string(st.Kind))+" "+st.Name)
			}
			what = strings.Join(parts, ", ")
		}
		if d := time.Duration(op.Downtime); d > 0 {
			// How long a volume backup or restore kept its workloads stopped.
			what = strings.TrimPrefix(what+", down "+d.Round(100*time.Millisecond).String(), ", ")
		}
		what = truncate(what, 100)
		user := op.Actor
		if user == "" {
			user = "-" // recorded before karga-agent knew its clients
		}
		rows = append(rows, []string{when(op.StartedAt), op.Release, string(op.Type), strconv.Itoa(op.Revision), user, string(op.Status), what})
	}
	return rows
}

// truncate cuts s to n characters (runes), ending it with "..." when it was longer: a table cell
// stays readable; -o json and -o yaml keep the whole text.
func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-3]) + "..."
	}
	return s
}
