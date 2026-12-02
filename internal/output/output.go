// Package output is how the karga CLI shows what karga-agent answers: tables for people, colored
// state words, JSON and YAML for programs, plans and their diffs. It knows no command.
package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hasankaradmir/karga-sdk/api"
	"go.yaml.in/yaml/v3"
	"golang.org/x/term"
)

// Format is the output format (--output).
type Format string

// Formats.
const (
	Text Format = "text"
	JSON Format = "json"
	YAML Format = "yaml"
)

// Printer writes to W in Format; Color is "always", "never" or "auto" (--color).
type Printer struct {
	W      io.Writer
	Format Format
	Color  string
}

// OOMKilled is the word a workload killed for want of memory is shown with.
const OOMKilled = "oom-killed"

// IsTerminal reports whether w is an interactive terminal.
func IsTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// WriteJSON writes v as indented JSON.
func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// Structured reports whether the output is for programs (json or yaml).
func (p Printer) Structured() bool { return p.Format == JSON || p.Format == YAML }

// Write prints v as JSON or YAML, as Format says. An empty list is [], never null.
func (p Printer) Write(v any) error {
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Slice && rv.IsNil() {
		v = []any{}
	}
	if p.Format == YAML {
		return p.writeYAML(v, "")
	}
	return WriteJSON(p.W, v)
}

// WriteStreamed prints one item of a stream: a line of JSON, or a YAML document.
func (p Printer) WriteStreamed(v any) error {
	if p.Format == YAML {
		return p.writeYAML(v, "---\n")
	}
	return json.NewEncoder(p.W).Encode(v)
}

func (p Printer) writeYAML(v any, prefix string) error {
	b, err := ToYAMLViaJSON(v)
	if err != nil {
		return err
	}
	_, err = io.WriteString(p.W, prefix+string(b))
	return err
}

// ToYAMLViaJSON prints v as YAML using its JSON field names (resources only have json tags).
func ToYAMLViaJSON(v any) ([]byte, error) {
	js, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var generic any
	if err := json.Unmarshal(js, &generic); err != nil {
		return nil, err
	}
	return ToYAML(generic)
}

// Colorful reports whether tables are colored: --color always, or auto on a terminal without
// NO_COLOR (https://no-color.org).
func (p Printer) Colorful() bool {
	switch p.Color {
	case "always":
		return true
	case "never":
		return false
	}
	return !p.Structured() && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" && IsTerminal(p.W)
}

// ANSI colors used for state words.
const (
	colorReset  = "\x1b[0m"
	colorRed    = "\x1b[31m"
	colorGreen  = "\x1b[32m"
	colorYellow = "\x1b[33m"
)

// StateColor picks a color for words karga prints in status columns ("" for none).
func StateColor(cell string) string {
	switch {
	case cell == "":
		return ""
	case strings.Contains(cell, OOMKilled) || strings.Contains(cell, string(api.HealthUnhealthy)):
		return colorRed
	}
	// The API's words, and Docker's container states the gateway's health shows (dead, restarting).
	switch strings.SplitN(cell, ",", 2)[0] {
	case string(api.HealthHealthy), string(api.ActualRunning), string(api.ReleaseDeployed), string(api.DesiredApplied), string(api.ActualPresent),
		string(api.OperationSucceeded), string(api.ActualRouted):
		return colorGreen
	case string(api.ReleaseFailed), string(api.ReleaseUnreadable), string(api.ActualMissing), string(api.ActualExited), string(api.ActualNotRouted), "dead", string(api.OperationAborted):
		return colorRed
	case string(api.HealthStarting), string(api.ReleasePending), string(api.ReleaseDeploying), string(api.ReleaseUpgrading), string(api.ReleaseUninstalling),
		string(api.ActualCreated), "restarting":
		return colorYellow
	}
	return ""
}

// stateColumns are the table columns whose words StateColor colors; others (names, descriptions)
// are never colored, whatever they say.
var stateColumns = map[string]bool{"STATUS": true, "DESIRED": true, "ACTUAL": true, "HEALTH/BACKEND": true}

// Table writes aligned columns separated by two spaces. Cells are padded before they are colored,
// so color codes never shift the columns.
func (p Printer) Table(header string, rows [][]string) error {
	head := strings.Split(header, "\t")
	all := append([][]string{head}, rows...)
	for _, r := range all[1:] {
		for i := range r {
			r[i] = Printable(r[i])
		}
	}
	width := columnWidths(all)
	color := p.Colorful()
	var b strings.Builder
	for n, r := range all {
		for i, c := range r {
			b.WriteString(p.cell(c, i, len(r), width[i], color && n > 0 && i < len(head) && stateColumns[head[i]]))
		}
		b.WriteString("\n")
	}
	_, err := io.WriteString(p.W, b.String())
	return err
}

// columnWidths is the widest cell of each column of rows, in runes.
func columnWidths(rows [][]string) []int {
	var width []int
	for _, r := range rows {
		for i, c := range r {
			if i >= len(width) {
				width = append(width, 0)
			}
			width[i] = max(width[i], utf8.RuneCountInString(c))
		}
	}
	return width
}

// cell is cell c of column i of a row of n cells, padded to width (but the last); colored, when
// paint is set and c is a state with a color.
func (Printer) cell(c string, i, n, width int, paint bool) string {
	cell := c
	if i < n-1 {
		cell += strings.Repeat(" ", width-utf8.RuneCountInString(c)+2)
	}
	if code := StateColor(c); paint && code != "" {
		cell = code + c + colorReset + cell[len(c):]
	}
	return cell
}

// Printable shows the control characters of s, text karga-agent sent (an error, an event's
// detail), as escapes: an escape sequence in it cannot rewrite or recolor the terminal. Line
// breaks and tabs stay.
func Printable(s string) string {
	if strings.IndexFunc(s, isEscaped) < 0 {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if isEscaped(r) {
			fmt.Fprintf(&b, "\\x%02x", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isEscaped(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }

// Paint colors one state word when tables are colored.
func (p Printer) Paint(word string) string {
	if code := StateColor(word); code != "" && p.Colorful() {
		return code + word + colorReset
	}
	return word
}

// ToYAML marshals v with 2-space indentation and sorted map keys.
func ToYAML(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ShowTable prints v for programs and, for people, a table of items: header, then row(i, item) for
// each.
func ShowTable[T any](p Printer, v any, items []T, header string, row func(int, T) []string) error {
	if p.Structured() {
		return p.Write(v)
	}
	rows := make([][]string, 0, len(items))
	for i, it := range items {
		rows = append(rows, row(i, it))
	}
	return p.Table(header, rows)
}

// Show prints v for programs and, for people, what text writes.
func (p Printer) Show(v any, text func() error) error {
	if p.Structured() {
		return p.Write(v)
	}
	return text()
}

// Report ends a command that changed something: v for programs, the formatted line for people.
func (p Printer) Report(v any, format string, args ...any) error {
	if p.Structured() {
		return p.Write(v)
	}
	_, err := fmt.Fprintf(p.W, format, args...)
	return err
}
