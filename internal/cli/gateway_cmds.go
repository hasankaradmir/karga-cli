package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hasankaradmir/karga-sdk/api"

	"github.com/hasankaradmir/karga-cli/internal/output"
)

func newGatewayCmd(a *app) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gateway",
		Short: "Configure the host gateway: where it listens and on which listeners",
		Long: "The gateway is the host's single entry point. Its administrator decides where it listens\n" +
			"(listen, default 127.0.0.1), on which ports (listeners) and whether it logs requests\n" +
			"(accessLog), in the gateway document: karga gateway edit, or get, diff and apply -f.\n" +
			"Packages only attach their Services to listeners by name and can open nothing themselves.",
	}
	cmd.AddCommand(newGatewayStatusCmd(a), newListenerCmd(a))
	addDocumentCmds(a, cmd)
	return cmd
}

func newGatewayStatusCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the gateway's health and the listeners and routes it serves",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s := a.backend()
			health, err := s.GetGatewayHealth(cmd.Context())
			if err != nil {
				return err
			}
			routes, err := s.ListGatewayRoutes(cmd.Context())
			if err != nil {
				return err
			}
			if routes == nil && a.out().Structured() { // inside an object: write only turns a top-level list into []
				routes = []api.Exposed{}
			}
			return a.out().Show(map[string]any{"gateway": health, "routes": routes}, func() error { return a.printGatewayStatus(health, routes) })
		},
	}
}

// printGatewayStatus shows the gateway's health and settings, then the routes it serves.
func (a *app) printGatewayStatus(health api.GatewayState, routes []api.Exposed) error {
	access := "off"
	if health.AccessLog {
		access = "on (karga logs --gateway)"
	}
	_, _ = fmt.Fprintf(a.stdout, "Gateway:    %s\n", gatewayState(health))
	if health.Image != "" {
		_, _ = fmt.Fprintf(a.stdout, "Image:      %s\n", health.Image)
	}
	_, _ = fmt.Fprintf(a.stdout, "Listen:     %s\n", strings.Join(health.Listen, ", "))
	_, _ = fmt.Fprintf(a.stdout, "Access log: %s\n", access)
	if health.Revision > 0 {
		_, _ = fmt.Fprintf(a.stdout, "Settings:   revision %d (karga gateway history)\n", health.Revision)
	}
	_, _ = fmt.Fprintln(a.stdout)
	var rows [][]string
	for _, r := range routes {
		rows = append(rows, []string{r.Listener, r.Route, r.Release, r.Service, r.Upstream})
	}
	return a.out().Table("LISTENER\tROUTE\tRELEASE\tSERVICE\tUPSTREAM", rows)
}

// gatewayState is the gateway's container state, and whether Envoy is ready.
func gatewayState(health api.GatewayState) string {
	state := health.Container
	switch {
	case health.Container == string(api.ActualMissing):
		state = "not running (nothing is exposed)"
	case health.Ready:
		state += ", ready (Envoy " + health.Version + ")"
	case health.Error != "":
		state += ", admin API unreachable: " + output.Printable(health.Error)
	default:
		state += ", not ready"
	}
	return state
}

// printGatewayPlan shows what applying a gateway document changes; problems make the command fail
// (exit 2).
func (a *app) printGatewayPlan(plan api.GatewayPlan) error {
	if err := a.out().Show(plan, func() error { a.printGatewayPlanText(plan); return nil }); err != nil {
		return err
	}
	if len(plan.Problems) > 0 {
		return usageError{fmt.Errorf("the gateway document has %d problem(s); nothing was applied", len(plan.Problems))}
	}
	return nil
}

// printGatewayPlanText shows plan for people: a line per change, then its problems.
func (a *app) printGatewayPlanText(plan api.GatewayPlan) {
	for _, c := range plan.Changes {
		_, _ = fmt.Fprintln(a.stdout, changeLine(c))
	}
	for _, p := range plan.Problems {
		_, _ = fmt.Fprintln(a.stderr, "problem: "+p)
	}
	if len(plan.Changes) == 0 && len(plan.Problems) == 0 {
		_, _ = fmt.Fprintln(a.stdout, "no changes")
	}
}

// changeLine is one change of a gateway plan: +, - or ~, what changes, and which fields.
func changeLine(c api.GatewayChange) string {
	sign := map[string]string{"add": "+", "remove": "-"}[c.Action]
	if sign == "" {
		sign = "~"
	}
	line := sign + " " + c.Kind
	if c.Name != "" {
		line += " " + c.Name
	}
	if len(c.Fields) > 0 {
		line += ": " + strings.Join(c.Fields, ", ")
	}
	return line
}

// optionsText lists the options that are set, or "-".
func optionsText(o api.ListenerOptions) string {
	var out []string
	redirect := ""
	if o.RedirectHTTPS {
		redirect = "on"
	}
	for _, kv := range [][2]string{{"timeout", o.Timeout}, {"idle-timeout", o.IdleTimeout}, {"max-body", o.MaxBody},
		{"rate-limit", o.RateLimit}, {"proxy-protocol", o.ProxyProtocol}, {"redirect-https", redirect}} {
		if kv[1] != "" {
			out = append(out, kv[0]+"="+kv[1])
		}
	}
	if len(out) == 0 {
		return "-"
	}
	return strings.Join(out, " ")
}

func newListenerCmd(a *app) *cobra.Command {
	cmd := &cobra.Command{Use: "listener", Short: "Show the ports services can be exposed on (defined in the gateway document)"}
	cmd.AddCommand(newListenerListCmd(a))
	return cmd
}

func newListenerListCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the listeners and the services using them",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s := a.backend()
			gs, err := s.GetGatewaySettings(cmd.Context())
			if err != nil {
				return err
			}
			settings, users := gs.Config, gs.Users
			v := map[string]any{"listen": settings.Listen, "listeners": settings.Listeners, "users": users}
			return output.ShowTable(a.out(), v, settings.Listeners, "NAME\tPORT\tPROTOCOL\tOPTIONS\tSERVICES", func(_ int, l api.Listener) []string {
				return []string{l.Name, strconv.Itoa(l.Port), string(l.Protocol), optionsText(l.ListenerOptions), strings.Join(users[l.Name], ", ")}
			})
		},
	}
}
