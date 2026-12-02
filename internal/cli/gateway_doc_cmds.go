package cli

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/hasankaradmir/karga-sdk/api"

	"github.com/hasankaradmir/karga-cli/internal/output"
)

// addDocumentCmds adds the commands that read and apply the gateway settings as a document (kind
// Gateway), kept by the user wherever they like; karga keeps the revisions applied.
func addDocumentCmds(a *app, cmd *cobra.Command) {
	cmd.AddCommand(newGatewayGetCmd(a), newGatewayDiffCmd(a), newGatewayApplyCmd(a), newGatewayEditCmd(a),
		newGatewayHistoryCmd(a), newGatewayRollbackCmd(a))
}

func newGatewayGetCmd(a *app) *cobra.Command {
	var rev int
	get := &cobra.Command{
		Use:   "get [--revision N]",
		Short: "Print the gateway settings in force (or revision N) as a document to edit and apply",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			doc, err := a.backend().GetGateway(cmd.Context(), api.GatewayGetRequest{Revision: rev})
			if err != nil {
				return err
			}
			if a.output == outputJSON {
				var v any
				if err := yaml.Unmarshal(doc.Content, &v); err != nil {
					return err
				}
				return a.out().Write(v)
			}
			_, err = a.stdout.Write(doc.Content)
			return err
		},
	}
	get.Flags().IntVar(&rev, "revision", 0, "revision to print (default: the one in force)")
	return get
}

func newGatewayDiffCmd(a *app) *cobra.Command {
	var file string
	diff := &cobra.Command{
		Use:   "diff -f <file|->",
		Short: "Show what applying a gateway document changes; changes nothing",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			content, err := readDocument(cmd, file)
			if err != nil {
				return err
			}
			plan, err := a.backend().DiffGateway(cmd.Context(), api.GatewayDocument{Content: content})
			if err != nil {
				return err
			}
			return a.printGatewayPlan(plan)
		},
	}
	diff.Flags().StringVarP(&file, "file", "f", "", "gateway document (- for stdin)")
	_ = diff.MarkFlagRequired("file")
	return diff
}

func newGatewayApplyCmd(a *app) *cobra.Command {
	var file string
	apply := &cobra.Command{
		Use:   "apply -f <file|->",
		Short: "Apply a gateway document as a new revision; if the gateway does not route with it, the revision in force stays",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			content, err := readDocument(cmd, file)
			if err != nil {
				return err
			}
			return a.applyDocument(cmd, content, "apply", nil)
		},
	}
	apply.Flags().StringVarP(&file, "file", "f", "", "gateway document (- for stdin)")
	_ = apply.MarkFlagRequired("file")
	return apply
}

func newGatewayHistoryCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "history",
		Short: "List the gateway settings revisions kept (the last 10)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			revs, err := a.backend().ListGatewayHistory(cmd.Context())
			if err != nil {
				return err
			}
			return output.ShowTable(a.out(), revs, revs, "REVISION\tTIME\tACTOR\tSOURCE", func(i int, r api.GatewayRevision) []string {
				mark := ""
				if i == len(revs)-1 {
					mark = " (in force)"
				}
				return []string{strconv.Itoa(r.Revision) + mark, when(r.Time), r.Actor, r.Source}
			})
		},
	}
}

func newGatewayRollbackCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "rollback [revision]",
		Short: "Apply an earlier revision of the gateway settings again (default: the one before the one in force)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s := a.backend()
			var n int
			if len(args) == 1 {
				var err error
				if n, err = strconv.Atoi(args[0]); err != nil || n < 1 {
					return usageError{fmt.Errorf("revision %q: want a number from karga gateway history", args[0])}
				}
			} else {
				revs, err := s.ListGatewayHistory(cmd.Context())
				if err != nil {
					return err
				}
				if len(revs) < 2 {
					return fmt.Errorf("no earlier gateway settings revision to roll back to")
				}
				n = revs[len(revs)-2].Revision
			}
			doc, err := s.GetGateway(cmd.Context(), api.GatewayGetRequest{Revision: n})
			if err != nil {
				return err
			}
			return a.applyDocument(cmd, doc.Content, "rollback "+strconv.Itoa(n), nil)
		},
	}
}

// applyDocument shows what a gateway document changes (planned: the plan of content, if the caller
// has it), asks for its risk, and applies it. With -o json or yaml it writes one document: the plan,
// and the revision once applied.
func (a *app) applyDocument(cmd *cobra.Command, content []byte, source string, planned *api.GatewayPlan) error {
	s := a.backend()
	if planned == nil {
		p, err := s.DiffGateway(cmd.Context(), api.GatewayDocument{Content: content})
		if err != nil {
			return err
		}
		planned = &p
	}
	plan := *planned
	if !a.out().Structured() || len(plan.Changes) == 0 || len(plan.Problems) > 0 {
		if err := a.printGatewayPlan(plan); err != nil || len(plan.Changes) == 0 {
			return err
		}
	}
	// karga-agent refuses it if the settings changed since the plan shown (exit 5).
	req := api.GatewayApplyRequest{GatewayDocument: api.GatewayDocument{Content: content}, Source: source, ExpectRevision: plan.Revision}
	if err := a.confirm(cmd, plan.Risk, &req.Confirmed); err != nil {
		return err
	}
	rev, err := s.ApplyGateway(cmd.Context(), req)
	if err != nil {
		return err
	}
	if a.out().Structured() {
		return a.out().Write(struct {
			Plan     api.GatewayPlan     `json:"plan"`
			Revision api.GatewayRevision `json:"revision"`
		}{plan, rev})
	}
	_, err = fmt.Fprintf(a.stdout, "gateway settings applied (revision %d)\n", rev.Revision)
	return err
}

// readDocument reads a gateway document from path, or stdin for "-".
func readDocument(cmd *cobra.Command, path string) ([]byte, error) {
	r := cmd.InOrStdin()
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		r = f
	}
	data, err := io.ReadAll(io.LimitReader(r, api.MaxGatewayDocument+1))
	if err == nil && len(data) > api.MaxGatewayDocument {
		err = fmt.Errorf("%s: more than %d bytes", path, api.MaxGatewayDocument)
	}
	return data, err
}

// problemPrefix marks the lines edit adds to say what is wrong with the document.
const problemPrefix = "# problem: "

// newGatewayEditCmd edits the gateway settings in force like kubectl edit: in $KARGA_EDITOR or
// $EDITOR (default vi); a document with problems opens again with them on top; saving it
// unchanged gives up.
func newGatewayEditCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "edit",
		Short: "Edit the gateway settings in force in your editor, then apply them as a new revision",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return a.editGateway(cmd) },
	}
}

// editGateway edits the gateway document in a temporary file, which it removes unless the user's
// changes are left in it.
func (a *app) editGateway(cmd *cobra.Command) error {
	doc, err := a.backend().GetGateway(cmd.Context(), api.GatewayGetRequest{})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp("", "karga-gateway-*.yaml")
	if err != nil {
		return err
	}
	path := f.Name()
	_ = f.Close()
	keep, err := a.editLoop(cmd, path, doc.Content)
	if !keep {
		_ = os.Remove(path)
	}
	return err
}

// editLoop opens the document orig in the editor until it is applied, given up or fails; a
// document with problems opens again with them on top. keep says the user's changes stay in path.
func (a *app) editLoop(cmd *cobra.Command, path string, orig []byte) (keep bool, err error) {
	s := a.backend()
	content := orig
	for {
		edited, err := editOnce(cmd, path, content)
		if err != nil {
			return false, err
		}
		if string(edited) == string(content) {
			if string(content) == string(orig) {
				_, _ = fmt.Fprintln(a.stdout, "edit cancelled, no changes")
				return false, nil
			}
			return true, fmt.Errorf("edit cancelled; your changes are in %s (karga gateway apply -f %s)", path, path)
		}
		clean := withoutProblems(edited)
		plan, err := s.DiffGateway(cmd.Context(), api.GatewayDocument{Content: clean})
		if err != nil {
			return true, fmt.Errorf("%w; your changes are in %s", err, path)
		}
		if len(plan.Problems) > 0 {
			content = withProblems(clean, plan.Problems)
			continue
		}
		if err := a.applyDocument(cmd, clean, "edit", &plan); err != nil {
			return true, fmt.Errorf("%w; your changes are in %s", err, path)
		}
		return false, nil
	}
}

// editOnce writes content to path, opens it in the editor and returns what the user saved.
func editOnce(cmd *cobra.Command, path string, content []byte) ([]byte, error) {
	if err := os.WriteFile(path, content, 0o600); err != nil {
		return nil, err
	}
	if err := runEditor(cmd, path); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// runEditor opens path in $KARGA_EDITOR, $EDITOR or vi, on the terminal.
func runEditor(cmd *cobra.Command, path string) error {
	editor := os.Getenv("KARGA_EDITOR")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
	}
	args := strings.Fields(editor)
	c := exec.CommandContext(cmd.Context(), args[0], append(args[1:], path)...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, cmd.OutOrStdout(), cmd.ErrOrStderr()
	if err := c.Run(); err != nil {
		return fmt.Errorf("editor %s: %w", editor, err)
	}
	return nil
}

// withProblems puts the problems on top of a document, as comments.
func withProblems(doc []byte, problems []string) []byte {
	var b strings.Builder
	for _, p := range problems {
		b.WriteString(problemPrefix + p + "\n")
	}
	b.WriteString("# Fix them and save, or save without a change to give up.\n")
	b.Write(doc)
	return []byte(b.String())
}

// withoutProblems removes the lines withProblems added.
func withoutProblems(doc []byte) []byte {
	lines := strings.SplitAfter(string(doc), "\n")
	for len(lines) > 0 && (strings.HasPrefix(lines[0], problemPrefix) || strings.HasPrefix(lines[0], "# Fix them and save")) {
		lines = lines[1:]
	}
	return []byte(strings.Join(lines, ""))
}
