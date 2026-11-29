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
)

// oomKilled marks, in the health column, a container whose last run hit its memory limit.
const oomKilled = "oom-killed"

func newStatusCmd(a *app) *cobra.Command {
	var watch bool
	var interval time.Duration
	var count int
	cmd := &cobra.Command{
		Use:   "status <release>",
		Short: "Compare a release's desired state with the runtime",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			switch {
			case watch && interval <= 0:
				return usageError{fmt.Errorf("--interval must be positive, got %s", interval)}
			case !watch && cmd.Flags().Changed("count"):
				return usageError{errors.New("--count needs --watch")}
			}
			s := a.backend()
			if !watch {
				rep, err := a.printStatus(cmd.Context(), s, args[0])
				if err == nil && !rep.Healthy() {
					return &ExitCodeError{Code: ExitUnhealthy} // the report says why
				}
				return err
			}
			tty := isTerminal(a.stdout)
			var last *api.StatusReport // what the watch ends on decides its exit code, as for status
			end := func() error {
				if last != nil && !last.Healthy() {
					return &ExitCodeError{Code: ExitUnhealthy}
				}
				return nil
			}
			err := poll(cmd.Context(), interval, func(n int) (bool, error) {
				if a.structured() { // one document per refresh
					rep, err := s.Status(cmd.Context(), api.ReleaseRequest{Name: args[0]})
					if err != nil {
						return false, err
					}
					if err := a.writeStreamed(rep); err != nil {
						return false, err
					}
					last = rep
				} else {
					if tty {
						_, _ = io.WriteString(a.stdout, "\x1b[H\x1b[2J") // clear and redraw
					} else if n > 1 {
						_, _ = io.WriteString(a.stdout, "\n")
					}
					_, _ = fmt.Fprintf(a.stdout, "Every %s: karga status %s    %s\n\n", interval, args[0], time.Now().Format("15:04:05"))
					rep, err := a.printStatus(cmd.Context(), s, args[0])
					if err != nil {
						return false, err
					}
					last = rep
				}
				return count > 0 && n >= count, nil
			})
			if err != nil {
				return err
			}
			return end()
		},
	}
	cmd.Flags().BoolVarP(&watch, "watch", "w", false, "refresh until interrupted")
	cmd.Flags().DurationVar(&interval, "interval", 2*time.Second, "time between refreshes with --watch")
	cmd.Flags().IntVar(&count, "count", 0, "with --watch, stop after this many refreshes (0: until interrupted); exit 6 if the last one is unhealthy")
	return cmd
}

func (a *app) printStatus(ctx context.Context, s api.Backend, name string) (*api.StatusReport, error) {
	rep, err := s.Status(ctx, api.ReleaseRequest{Name: name})
	if err != nil {
		return nil, err
	}
	if a.structured() {
		return rep, a.write(rep)
	}
	r := rep.Release
	_, _ = fmt.Fprintf(a.stdout, "Release:  %s\nStatus:   %s\nRevision: %d\nPackage:  %s %s\nUpdated:  %s\n",
		r.Name, a.paint(string(r.Status)), r.CurrentRevision, r.PackageName, r.PackageVersion, when(r.UpdatedAt))
	if rc := rep.Reconcile; rc != nil {
		line := "never needed"
		if !rc.Last.IsZero() {
			line = when(rc.Last) + ", " + string(rc.Status)
			if rc.Error != "" {
				line += ": " + Printable(rc.Error)
			}
		}
		if r.Paused {
			line = "paused (karga resume " + r.Name + ")"
		}
		_, _ = fmt.Fprintf(a.stdout, "Repaired: %s\n", line)
	}
	_, _ = fmt.Fprintln(a.stdout)
	var rows [][]string
	for _, x := range rep.Resources {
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
		rows = append(rows, []string{x.Kind, x.Name, x.RuntimeName, strconv.Itoa(x.Revision), string(x.Desired), string(x.Actual), restarts, health})
	}
	if err := a.table("KIND\tNAME\tRUNTIME NAME\tREVISION\tDESIRED\tACTUAL\tRESTARTS\tHEALTH/BACKEND", rows); err != nil {
		return nil, err
	}
	if len(rep.Orphans) > 0 {
		_, _ = fmt.Fprintf(a.stdout, "\nNot tracked by karga: %s\n", strings.Join(rep.Orphans, ", "))
	}
	if rep.Interrupted != "" {
		_, _ = fmt.Fprintf(a.stdout, "\nWARNING: operation still marked running: %s\n", rep.Interrupted)
	}
	if rc := rep.Reconcile; rc != nil && len(rc.GaveUp) > 0 {
		_, _ = fmt.Fprintf(a.stdout, "\nkarga-server gave up repairing (karga reconcile %s retries):\n", r.Name)
		for _, what := range slices.Sorted(maps.Keys(rc.GaveUp)) {
			_, _ = fmt.Fprintf(a.stdout, "  %s: %s\n", what, rc.GaveUp[what])
		}
	}
	return rep, nil
}

func newReconcileCmds(a *app) []*cobra.Command {
	return []*cobra.Command{newReconcileCmd(a), newPauseCmd(a, "pause", "Stop karga-server from repairing a release (for maintenance)", true),
		newPauseCmd(a, "resume", "Let karga-server repair a release again", false), newEventsCmd(a)}
}

func newReconcileCmd(a *app) *cobra.Command {
	var emptyVolumes bool
	reconcile := &cobra.Command{
		Use:   "reconcile <release>",
		Short: "Repair a release now: bring what runs back to its current revision",
		Long: "karga-server does this on its own after container events and every 30 seconds. This runs it now\n" +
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
			if a.structured() {
				if err := a.write(res); err != nil || !failed {
					return err
				}
				return &ExitCodeError{Code: ExitFailure}
			}
			switch {
			case res.Skipped != "":
				_, err = fmt.Fprintf(a.stdout, "Release %q not reconciled: %s\n", res.Release, res.Skipped)
			case len(res.Actions) == 0:
				_, err = fmt.Fprintf(a.stdout, "Release %q runs as its revision; nothing to repair.\n", res.Release)
			default:
				_, err = fmt.Fprintf(a.stdout, "Release %q repaired:\n", res.Release)
				for _, st := range res.Actions {
					line := fmt.Sprintf("  %s %s %s: %s", st.Action, strings.ToLower(st.Kind), st.Name, st.Status)
					if st.Error != "" {
						line += " (" + Printable(st.Error) + ")"
					}
					_, _ = fmt.Fprintln(a.stdout, line)
				}
			}
			if err == nil && failed {
				err = &ExitCodeError{Code: ExitFailure}
			}
			return err
		},
	}
	reconcile.Flags().BoolVar(&emptyVolumes, "empty-volumes", false, "create the release's Volumes missing in Docker, empty")
	return reconcile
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
			return a.report(map[string]any{"release": args[0], "paused": paused},
				"Release %q %sd: karga-server %s repair it.\n", args[0], use, map[bool]string{true: "does not", false: "will"}[paused])
		},
	}
}

func newEventsCmd(a *app) *cobra.Command {
	var limit int
	var follow bool
	events := &cobra.Command{
		Use:   "events [release]",
		Short: "Show what was done to releases, oldest first: commands and karga-server's repairs",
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
			switch {
			case a.structured() && !follow:
				return a.write(ops)
			case a.structured():
				for _, op := range ops {
					if err := a.writeStreamed(op); err != nil {
						return err
					}
				}
			default:
				if err := a.table("TIME\tRELEASE\tOPERATION\tREVISION\tUSER\tSTATUS\tWHAT", eventRows(ops)); err != nil {
					return err
				}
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

// eventRows renders operations for karga events; running ones show as such.
// followEvery is how often events -f asks for news.
var followEvery = 2 * time.Second

// followEvents prints, every followEvery, the operations that began after those shown (ops), and
// once more each one shown running when it has ended. It asks from the oldest one still running,
// so one request has both; MaxEvents bounds it.
func (a *app) followEvents(ctx context.Context, s api.Backend, name string, ops []api.Operation) error {
	running := map[int64]bool{}
	var last int64
	seen := func(ops []api.Operation) {
		for _, op := range ops {
			if op.Status == opRunning {
				running[op.ID] = true
			} else {
				delete(running, op.ID)
			}
			last = max(last, op.ID)
		}
	}
	seen(ops)
	return poll(ctx, followEvery, func(int) (bool, error) {
		after := last
		for id := range running {
			after = min(after, id-1)
		}
		more, err := s.Events(ctx, api.EventsRequest{Name: name, AfterID: after, Limit: api.MaxEvents})
		if err != nil {
			return false, err
		}
		slices.Reverse(more)
		var news []api.Operation
		for _, op := range more {
			if op.ID > last || (running[op.ID] && op.Status != opRunning) {
				news = append(news, op)
			}
		}
		seen(news)
		if a.structured() {
			for _, op := range news {
				if err := a.writeStreamed(op); err != nil {
					return false, err
				}
			}
			return false, nil
		}
		for _, row := range eventRows(news) {
			_, _ = fmt.Fprintln(a.stdout, strings.Join(row, "  "))
		}
		return false, nil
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

// opRunning is the status of an operation that has not ended.
const opRunning = "running"

func eventRows(ops []api.Operation) [][]string {
	var rows [][]string
	for _, op := range ops {
		what := op.Error
		if what == "" {
			var parts []string
			for _, st := range op.Steps {
				parts = append(parts, st.Action+" "+strings.ToLower(st.Kind)+" "+st.Name)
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
			user = "-" // recorded before karga-server knew its clients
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
