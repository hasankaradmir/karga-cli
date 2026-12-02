package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/hasankaradmir/karga-sdk/api"

	"github.com/hasankaradmir/karga-cli/internal/output"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/hasankaradmir/karga-sdk/packages"
)

// valueOpts holds the value override flags shared by template, lint, install and upgrade.
type valueOpts struct {
	files  []string
	sets   []packages.Set // --set and --set-string, in the order given
	strict bool
}

func addValueFlags(cmd *cobra.Command, v *valueOpts) {
	f := cmd.Flags()
	f.StringArrayVarP(&v.files, "values", "f", nil, "values file (repeatable, later files win; -f is --follow in logs and events)")
	f.Var(&setFlag{sets: &v.sets}, "set", "set values on the command line (a.b=c, repeatable; with --set-string, in the order given)")
	f.Var(&setFlag{sets: &v.sets, string: true}, "set-string", "set string values on the command line (repeatable)")
	f.BoolVar(&v.strict, "strict", false, "reject values not declared in values.schema.json")
}

// setFlag is --set or --set-string: both append to one list, so they apply in the order given.
type setFlag struct {
	sets   *[]packages.Set
	string bool
}

func (f *setFlag) Set(expr string) error {
	*f.sets = append(*f.sets, packages.Set{Expr: expr, String: f.string})
	return nil
}

func (f *setFlag) String() string {
	var exprs []string
	for _, s := range *f.sets {
		if s.String == f.string {
			exprs = append(exprs, s.Expr)
		}
	}
	return "[" + strings.Join(exprs, ",") + "]"
}

func (*setFlag) Type() string { return "stringArray" }

func (v *valueOpts) options(release string) packages.Options {
	return packages.Options{ReleaseName: release, Values: packages.ValueSources{Files: v.files, Sets: v.sets}, Strict: v.strict}
}

// input reads the values files: karga-agent cannot read the client's files.
func (v *valueOpts) input() (api.ValuesInput, error) {
	in := api.ValuesInput{Strict: v.strict}
	for _, s := range v.sets {
		in.Sets = append(in.Sets, api.Set{Expr: s.Expr, String: s.String})
	}
	for _, f := range v.files {
		data, err := os.ReadFile(f)
		if err != nil {
			return in, err
		}
		in.Files = append(in.Files, data)
	}
	return in, nil
}

func newTemplateCmd(a *app) *cobra.Command {
	var vals valueOpts
	var showSecrets bool
	var revision int
	cmd := &cobra.Command{
		Use:   "template <release> <package>",
		Short: "Render a package locally without touching the runtime",
		Long: "Render a package locally without touching the runtime, as revision 1 of the release (--revision\n" +
			"another). It does not read the release's stored values: 'karga upgrade --dry-run -o yaml' shows\n" +
			"what an upgrade would deploy.",
		Args: cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			if revision < 1 {
				return usageError{fmt.Errorf("invalid --revision %d: revisions start at 1", revision)}
			}
			m, docs, err := renderTemplate(args[0], args[1], vals, revision, showSecrets)
			if err != nil {
				return err
			}
			return a.printTemplate(m.Package.Name, docs)
		},
	}
	addValueFlags(cmd, &vals)
	cmd.Flags().IntVar(&revision, "revision", 1, "the revision number templates see as .Release.Revision")
	cmd.Flags().BoolVar(&showSecrets, "show-secrets", false, "print secret values (Secret resources and writeOnly values) instead of <redacted>")
	return cmd
}

// renderTemplate renders package pkg as revision of release rel, its secrets redacted unless
// showSecrets.
func renderTemplate(rel, pkg string, vals valueOpts, revision int, showSecrets bool) (*packages.Manifest, []packages.Document, error) {
	p, err := packages.Load(pkg)
	if err != nil {
		return nil, nil, err
	}
	opts := vals.options(rel)
	opts.Revision = revision
	m, err := packages.Render(p, opts)
	if err != nil {
		return nil, nil, err
	}
	if showSecrets {
		return m, m.Documents, nil
	}
	docs, err := m.RedactedDocuments()
	return m, docs, err
}

// printTemplate prints the rendered documents of package pkgName: for programs, each with its
// source; for people, as a YAML stream with a source comment each.
func (a *app) printTemplate(pkgName string, docs []packages.Document) error {
	if a.out().Structured() {
		out := make([]map[string]any, len(docs))
		for i, d := range docs {
			var doc map[string]any
			if err := yaml.Unmarshal([]byte(d.Content), &doc); err != nil {
				return fmt.Errorf("templates/%s: %w", d.Source, err)
			}
			out[i] = map[string]any{"source": "templates/" + d.Source, "resource": doc}
		}
		return a.out().Write(out)
	}
	for _, d := range docs {
		if _, err := fmt.Fprintf(a.stdout, "---\n# Source: %s/templates/%s\n%s\n", pkgName, d.Source, d.Content); err != nil {
			return err
		}
	}
	return nil
}

type lintResult struct {
	Path     string   `json:"path"`
	Errors   []string `json:"errors"`
	Warnings []string `json:"warnings,omitempty"`
}

func newLintCmd(a *app) *cobra.Command {
	var vals valueOpts
	cmd := &cobra.Command{
		Use:   "lint <package>...",
		Short: "Check that packages are valid and render",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			results, failed := lintAll(args, vals)
			if err := a.out().Show(results, func() error { a.printLint(results, failed); return nil }); err != nil {
				return err
			}
			if failed > 0 {
				return &ExitCodeError{Code: ExitFailure} // the report says which and why
			}
			return nil
		},
	}
	addValueFlags(cmd, &vals)
	return cmd
}

// lintAll lints each package of paths, and counts those with errors.
func lintAll(paths []string, vals valueOpts) (results []lintResult, failed int) {
	results = make([]lintResult, 0, len(paths))
	for _, path := range paths {
		issues, warnings := packages.Lint(path, vals.options(""))
		if issues == nil {
			issues = []string{}
		}
		if len(issues) > 0 {
			failed++
		}
		results = append(results, lintResult{Path: path, Errors: issues, Warnings: warnings})
	}
	return results, failed
}

// printLint reports lint results for people: each package's errors and warnings, then a count.
func (a *app) printLint(results []lintResult, failed int) {
	for _, r := range results {
		_, _ = fmt.Fprintf(a.stdout, "==> Linting %s\n", r.Path)
		for _, e := range r.Errors {
			_, _ = fmt.Fprintf(a.stdout, "[ERROR] %s\n", e)
		}
		for _, w := range r.Warnings {
			_, _ = fmt.Fprintf(a.stdout, "[WARNING] %s\n", w)
		}
	}
	_, _ = fmt.Fprintf(a.stdout, "\n%d package(s) linted, %d failed\n", len(results), failed)
}

func newShowCmd(a *app) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Show package information",
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "package <package>",
			Short: "Show Package.yaml",
			Args:  cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				p, err := packages.Load(args[0])
				if err != nil {
					return err
				}
				if a.out().Structured() {
					return a.out().Write(p.Metadata)
				}
				out, err := output.ToYAML(p.Metadata)
				if err != nil {
					return err
				}
				_, err = a.stdout.Write(out)
				return err
			},
		},
		&cobra.Command{
			Use:   "values <package>",
			Short: "Show the package's default values.yaml",
			Args:  cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				p, err := packages.Load(args[0])
				if err != nil {
					return err
				}
				if a.out().Structured() {
					return a.out().Write(p.Values)
				}
				_, err = a.stdout.Write(p.RawValues)
				return err
			},
		},
		&cobra.Command{
			Use:   "readme <package>",
			Short: "Show the package's README.md",
			Args:  cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				p, err := packages.Load(args[0])
				if err != nil {
					return err
				}
				if a.out().Structured() {
					return a.out().Write(map[string]string{"readme": string(p.Readme)})
				}
				_, err = a.stdout.Write(p.Readme)
				return err
			},
		},
	)
	return cmd
}

func newCreateCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "create <dir>",
		Short: "Create a new package to start from (a web service with health checks and notes)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := createPackage(args[0]); err != nil {
				return err
			}
			return a.out().Report(map[string]string{"package": args[0]}, "Created package %s. Try: karga lint %s && karga install <release> %s\n", args[0], args[0], args[0])
		},
	}
}
