package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/hasankaradmir/karga-sdk/api"

	"github.com/hasankaradmir/karga-cli/internal/output"
)

func installed() *api.Result {
	return &api.Result{Release: "r", Revision: 2, From: 1, Status: api.ReleaseDeployed,
		Plan: api.Plan{Changes: []api.Change{
			{Kind: "Workload", Name: "web", Action: api.ActionUpdate, Strategy: "replace",
				Fields: []api.FieldChange{{Path: "spec.image", Old: `"nginx:1"`, New: `"nginx:2"`}}},
			{Kind: "Volume", Name: "cache", Action: api.ActionDelete, Notice: "its data is deleted"},
			{Kind: "Network", Name: "net", Action: api.ActionUnchanged},
		}},
		Warnings: []string{"workload web keeps image VOLUME /data in an anonymous volume"},
		Notes:    "r (revision 2) runs nginx:2."}
}

func TestDeploySendsPackageAndValues(t *testing.T) {
	e := newCLIEnv(t)
	e.f.result = installed()
	vals := filepath.Join(t.TempDir(), "prod.yaml")
	if err := os.WriteFile(vals, []byte("replicas: 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := e.mustRun("upgrade", "r", demo, "-f", vals, "--set-string", "b=007", "--set", "a=1",
		"--reuse-values", "--strategy", "recreate", "--delete-volumes", "--timeout", "1m", "--yes")
	u := e.f.upgrade
	if u == nil || u.Name != "r" || !u.ReuseValues || u.Strategy != "recreate" || !u.DeleteVolumes || u.Timeout != api.Duration(time.Minute) || u.HistoryMax != nil {
		t.Fatalf("request: %+v", u)
	}
	// The server cannot read the client's files: the package and the values file travel as content.
	if e.f.pkg == nil || e.f.pkg.Metadata.Name != "demo" {
		t.Fatalf("package archive not received: %+v", e.f.pkg)
	}
	// --set and --set-string travel in the order given.
	if len(u.Values.Files) != 1 || string(u.Values.Files[0]) != "replicas: 3\n" ||
		!reflect.DeepEqual(u.Values.Sets, []api.Set{{Expr: "b=007", String: true}, {Expr: "a=1"}}) {
		t.Fatalf("values: %+v", u.Values)
	}
	for _, want := range []string{`Release "r" upgraded (revision 2).`, "update workload web (replace)",
		"delete volume cache (its data is deleted)", "NOTES:\nr (revision 2) runs nginx:2."} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "net") || !strings.Contains(e.stderr, "Warning: workload web keeps image VOLUME") {
		t.Fatalf("unchanged resources listed or warning missing:\n%s\n%s", out, e.stderr)
	}
}

func TestDryRunPlan(t *testing.T) {
	e := newCLIEnv(t)
	res := installed()
	res.DryRun = true
	e.f.result = res
	out := e.mustRun("install", "r", demo, "--dry-run")
	for _, want := range []string{"Deployment Plan", "Revision: 1 -> 2", "~ WORKLOAD web (replace)", "- VOLUME cache (its data is deleted)",
		"0 to create, 1 to update, 1 to delete, 1 unchanged."} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if out := e.mustRun("install", "r", demo, "--dry-run", "--verbose"); !strings.Contains(out, `spec.image: "nginx:1" -> "nginx:2"`) {
		t.Fatalf("verbose:\n%s", out)
	}
	if !e.f.install.DryRun {
		t.Fatal("dry run not sent")
	}
}

func TestProgressAndErrors(t *testing.T) {
	e := newCLIEnv(t)
	e.f.events = []api.Event{{Kind: "Workload", Name: "web", Phase: api.PhaseCreate, Detail: "creating r-web"}}
	e.f.result = installed()
	e.f.err = errors.New("Workload \"web\": image nginx:9 was not found")
	_, err := e.run("rollback", "r", "1")
	if err == nil || !strings.Contains(err.Error(), "image nginx:9 was not found") || e.f.rollback.Revision != 1 {
		t.Fatalf("error from the server: %v", err)
	}
	if !strings.Contains(e.stderr, "workload web: creating r-web") {
		t.Fatalf("progress on stderr:\n%s", e.stderr)
	}
	if _, err := e.run("upgrade", "x", demo, "--strategy", "rolling"); err == nil || !strings.Contains(err.Error(), `invalid --strategy: "rolling" must be recreate or replace`) {
		t.Fatalf("strategy checked locally: %v", err)
	}
	if _, err := e.run("install", "d", "does/not/exist"); err == nil || !strings.Contains(err.Error(), "does/not/exist") {
		t.Fatalf("missing package: %v", err)
	}
	if _, err := e.run("list", "-o", "xml"); err == nil || !strings.Contains(err.Error(), `invalid --output "xml"`) {
		t.Fatalf("output: %v", err)
	}
}

func TestStatusTable(t *testing.T) {
	e := newCLIEnv(t)
	e.f.status = &api.StatusReport{
		Release: api.Release{Name: "r", Status: api.ReleaseDeployed, CurrentRevision: 3, PackageName: "shop", PackageVersion: "1.0.0", UpdatedAt: time.Now()},
		Resources: []api.ResourceStatus{
			{Kind: "Workload", Name: "web", RuntimeName: "r-web", Revision: 3, Desired: "applied", Actual: "running", Health: "healthy", Restarts: 4, OOMKilled: true},
			{Kind: "Service", Name: "web", RuntimeName: "r-karga-proxy", Revision: 3, Desired: "applied", Actual: "routed", Backend: "karga-web-r3"},
		},
		Orphans:   []string{"workload/r-old"},
		Reconcile: &api.ReconcileStatus{Last: time.Now(), Status: "succeeded", GaveUp: map[string]string{"Workload/web": "boom"}},
	}
	out := e.mustRun("status", "r")
	for _, want := range []string{"Status:   deployed", "Revision: 3", "Repaired: ", "succeeded", "healthy, oom-killed", "-> karga-web-r3",
		"Not tracked by karga: workload/r-old", "gave up repairing", "Workload/web: boom"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	e.f.status.Release.Paused = true
	if out := e.mustRun("status", "r"); !strings.Contains(out, "Repaired: paused (karga resume r)") {
		t.Fatalf("paused:\n%s", out)
	}
	var js api.StatusReport
	if err := json.Unmarshal([]byte(e.mustRun("status", "r", "-o", "json")), &js); err != nil || js.Resources[0].Restarts != 4 {
		t.Fatalf("json: %+v %v", js, err)
	}
}

func TestColorsAlignTables(t *testing.T) {
	e := newCLIEnv(t)
	e.f.releases = []api.Release{{Name: "web", Status: api.ReleaseDeployed, CurrentRevision: 1}, {Name: "db", Status: api.ReleaseFailed, CurrentRevision: 2}}
	plain := e.mustRun("list", "--color", "never")
	colored := e.mustRun("list", "--color", "always")
	if !strings.Contains(colored, "\x1b[") {
		t.Fatal("no colors with --color always")
	}
	if stripped := regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(colored, ""); stripped != plain {
		t.Fatalf("colored table misaligned:\n%s\n---\n%s", stripped, plain)
	}
}

func TestHistoryAndDiff(t *testing.T) {
	e := newCLIEnv(t)
	e.f.history = []api.Revision{
		{Release: "r", Number: 1, Status: api.RevisionDeployed, Description: "Install complete"},
		{Release: "r", Number: 2, Status: api.RevisionDeployed, Description: "Upgrade complete"},
	}
	e.f.diff = &api.RevisionDiff{Release: "r", From: 1, To: 2,
		Values:    []api.FieldChange{{Path: "tag", Old: `"a"`, New: `"b"`}},
		Resources: []api.ResourceDiff{{Kind: "Workload", Name: "web", Action: api.ActionUpdate, Fields: []api.FieldChange{{Path: "spec.image", Old: `"a"`, New: `"b"`}}}}}
	if out := e.mustRun("history", "r", "--diff"); !strings.Contains(out, "first") || !strings.Contains(out, "+0 ~1 -0, 1 values") {
		t.Fatalf("history --diff:\n%s", out)
	}
	// A failure's description is cut in the table, whole in -o json.
	long := `Upgrade failed: Workload "gitea": image gitea/gitea:does-not-exist was not found in its registry`
	e.f.history = append(e.f.history, api.Revision{Release: "r", Number: 3, Status: api.RevisionFailed, Description: long})
	if out := e.mustRun("history", "r"); !strings.Contains(out, `Upgrade failed: Workload "gitea": image gitea/gitea:does-...`) || strings.Contains(out, "registry") {
		t.Fatalf("history table:\n%s", out)
	}
	if out := e.mustRun("history", "r", "-o", "json"); !strings.Contains(out, "in its registry") {
		t.Fatalf("history json:\n%s", out)
	}
	out := e.mustRun("diff", "r", "1")
	for _, want := range []string{"revision 1 -> 2", `tag: "a" -> "b"`, "~ WORKLOAD web", `spec.image: "a" -> "b"`} {
		if !strings.Contains(out, want) {
			t.Errorf("diff misses %q:\n%s", want, out)
		}
	}
	if _, err := e.run("diff", "r", "x"); err == nil {
		t.Fatal("a revision must be a number")
	}
}

func TestGetCommands(t *testing.T) {
	e := newCLIEnv(t)
	if out := e.mustRun("get", "values", "r"); !strings.Contains(out, "password: <redacted>") || !strings.Contains(out, "replicas: 2") {
		t.Fatalf("values:\n%s", out)
	}
	if out := e.mustRun("get", "notes", "r"); !strings.Contains(out, "notes here") {
		t.Fatalf("notes:\n%s", out)
	}
	if out := e.mustRun("get", "manifest", "r"); !strings.Contains(out, "kind: Network") {
		t.Fatalf("manifest:\n%s", out)
	}
}

func TestStreams(t *testing.T) {
	e := newCLIEnv(t)
	e.f.logs = "web | line 1\nweb | line 2\n"
	if out := e.mustRun("logs", "r", "web", "--tail", "2"); out != e.f.logs {
		t.Fatalf("logs: %q", out)
	}

	// exec: stdin goes in, stdout and stderr come back, the exit code becomes karga's.
	var out, errOut bytes.Buffer
	cmd := e.root(&out, &errOut)
	cmd.SetIn(strings.NewReader("hello"))
	cmd.SetArgs([]string{"exec", "r", "web", "-i", "--", "cat"})
	e.f.exitCode = 3
	err := cmd.Execute()
	var exit *ExitCodeError
	if !errors.As(err, &exit) || exit.Code != 3 || out.String() != "out:hello" || errOut.String() != "to stderr" || e.f.execCmd[0] != "cat" {
		t.Fatalf("exec: %v %q %q %v", err, out.String(), errOut.String(), e.f.execCmd)
	}

	// Backups are written by the CLI: 0600, never over an existing file.
	dir := t.TempDir()
	e.f.backup = "TARBALL"
	file := filepath.Join(dir, "data.tar.gz")
	if out := e.mustRun("volume", "backup", "r", "data", file); !strings.Contains(out, "written to "+file+" (db, app were down for 1.2s)") || e.f.backupReq.Live {
		t.Fatalf("backup: %s %+v", out, e.f.backupReq)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("backup file: %v %v", info, err)
	}
	if b, _ := os.ReadFile(file); string(b) != "TARBALL" {
		t.Fatalf("backup content: %q", b)
	}
	if _, err := e.run("volume", "backup", "r", "data", file); err == nil {
		t.Fatal("backup over an existing file must fail")
	}
	if out := e.mustRun("volume", "restore", "--yes", "r", "data", file); !strings.Contains(out, "restored from "+file+" (db was down for 3s)") ||
		!strings.Contains(out, "'karga volume undo-restore r data' puts them back") || e.f.restored != "TARBALL" {
		t.Fatalf("restore: %s %q", out, e.f.restored)
	}
	if out := e.mustRun("volume", "restore", "--yes", "--merge", "--no-restore-point", "r", "data", file); strings.Contains(out, "undo-restore") ||
		!strings.Contains(out, "It has no restore point now") || !e.f.restoreReq.Merge || !e.f.restoreReq.NoRestorePoint {
		t.Fatalf("restore --merge --no-restore-point: %s %+v", out, e.f.restoreReq)
	}
	if out := e.mustRun("volume", "undo-restore", "--yes", "r", "data"); !strings.Contains(out, "back as it was before its last restore (db was down for 2s)") {
		t.Fatalf("undo-restore: %s", out)
	}
	live := filepath.Join(dir, "live.tar.gz")
	if _, err := e.run("volume", "backup", "--live", "r", "data", live); err != nil || !e.f.backupReq.Live {
		t.Fatalf("backup --live: %v %+v", err, e.f.backupReq)
	}
	// Workloads that do not get ready again leave the backup complete: it is kept.
	e.f.err = fmt.Errorf("volume data of r copied, but workload db did not get ready: %w", api.ErrNotReady)
	notReady := filepath.Join(dir, "not-ready.tar.gz")
	if _, err := e.run("volume", "backup", "r", "data", notReady); err == nil || !strings.Contains(err.Error(), notReady+" was written; volume data of r copied, but") {
		t.Fatalf("not ready: %v", err)
	}
	if b, err := os.ReadFile(notReady); err != nil || string(b) != "TARBALL" {
		t.Fatalf("the complete backup was removed: %q %v", b, err)
	}
	e.f.err = errors.New("volume data is not mounted")
	failed := filepath.Join(dir, "failed.tar.gz")
	if _, err := e.run("volume", "backup", "r", "data", failed); err == nil || !strings.Contains(err.Error(), "not mounted") {
		t.Fatalf("failed backup: %v", err)
	}
	if _, err := os.Stat(failed); err == nil {
		t.Fatal("a failed backup leaves no file")
	}
}

func TestGatewayCommands(t *testing.T) {
	e := newCLIEnv(t)
	e.f.health = api.GatewayState{Container: "running", Ready: true, Version: "1.36.13", Listen: []string{"127.0.0.1"}}
	e.f.exposed = []api.Exposed{{Listener: "http:80", Route: "shop.local/", Release: "shop", Service: "web:80", Upstream: "127.0.0.1:4001"}}
	out := e.mustRun("gateway", "status")
	for _, want := range []string{"running, ready (Envoy 1.36.13)", "Listen:     127.0.0.1", "Access log: off", "http:80", "shop.local/", "127.0.0.1:4001"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	e.f.health = api.GatewayState{Container: "missing", Listen: []string{"127.0.0.1"}}
	e.f.exposed = nil
	if out := e.mustRun("gateway", "status", "-o", "json"); !strings.Contains(out, `"routes": []`) {
		t.Fatalf("json:\n%s", out)
	}
	e.f.settings = api.GatewayConfig{Listen: []string{"127.0.0.1"}, Listeners: []api.Listener{{Name: "http", Port: 80, Protocol: api.ProtocolHTTP}, {Name: "https", Port: 443, Protocol: api.ProtocolHTTPS}}}
	e.f.users = map[string][]string{"http": {"shop/web"}}
	e.f.settings.Listeners[0].RateLimit = "100/s"
	if out := e.mustRun("gateway", "listener", "list"); !strings.Contains(out, "http   80    http      rate-limit=100/s  shop/web") {
		t.Fatalf("listeners:\n%s", out)
	}
}

func TestReconcileCommands(t *testing.T) {
	e := newCLIEnv(t)
	e.f.recon = &api.ReconcileResult{Release: "r", Actions: []api.Step{{Kind: "Workload", Name: "web", Action: "start", Status: "done"}}}
	if out := e.mustRun("reconcile", "r"); !strings.Contains(out, "start workload web: done") || !e.f.reconReq.Force || e.f.reconReq.EmptyVolumes {
		t.Fatalf("reconcile:\n%s %+v", out, e.f.reconReq)
	}
	if e.mustRun("reconcile", "--empty-volumes", "r"); !e.f.reconReq.EmptyVolumes {
		t.Fatalf("--empty-volumes: %+v", e.f.reconReq)
	}
	// A repair that failed fails the command, after it says what failed.
	e.f.recon = &api.ReconcileResult{Release: "r", Actions: []api.Step{{Kind: "Volume", Name: "data", Action: "create", Status: "failed", Error: "volume data is missing"}}}
	if out, err := e.run("reconcile", "r"); ExitCode(err) != ExitFailure || !strings.Contains(out, "create volume data: failed (volume data is missing)") {
		t.Fatalf("failed repair: exit %d\n%s", ExitCode(err), out)
	}
	e.f.recon = &api.ReconcileResult{Release: "r", Skipped: "paused"}
	if out := e.mustRun("reconcile", "r"); !strings.Contains(out, "not reconciled: paused") {
		t.Fatalf("skipped:\n%s", out)
	}
	e.f.recon = &api.ReconcileResult{Release: "r"}
	if out := e.mustRun("reconcile", "r"); !strings.Contains(out, "nothing to repair") {
		t.Fatalf("nothing:\n%s", out)
	}
	e.mustRun("pause", "r")
	e.mustRun("resume", "r")
	e.f.ops = []api.Operation{
		{ID: 2, Release: "r", Type: "reconcile", Revision: 1, Status: api.OperationSucceeded, StartedAt: time.Now(),
			Steps: []api.Step{{Kind: "Workload", Name: "web", Action: "start"}}},
		{ID: 1, Release: "r", Type: "install", Revision: 1, Status: api.OperationSucceeded, StartedAt: time.Now().Add(-time.Minute), Actor: "alice"},
	}
	out := e.mustRun("events", "r")
	if !strings.Contains(out, "USER") || !strings.Contains(out, "alice") || strings.Index(out, "install") > strings.Index(out, "reconcile") || !strings.Contains(out, "start workload web") {
		t.Fatalf("events, oldest first:\n%s", out)
	}
}

func TestDynamicCompletion(t *testing.T) {
	e := newCLIEnv(t)
	complete := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		cmd := e.root(&out, &bytes.Buffer{})
		cmd.SetArgs(append([]string{"__complete"}, args...))
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		var vals []string
		for _, l := range strings.Split(out.String(), "\n") {
			if l != "" && !strings.HasPrefix(l, ":") && !strings.HasPrefix(l, "Completion ended") {
				vals = append(vals, strings.SplitN(l, "\t", 2)[0])
			}
		}
		return strings.Join(vals, " ")
	}
	e.f.releases = []api.Release{{Name: "redis1"}, {Name: "web1"}}
	e.f.applied = []api.AppliedResource{{Kind: "Workload", Name: "api"}, {Kind: "Workload", Name: "web"}, {Kind: "Volume", Name: "data"}}
	e.f.history = []api.Revision{{Number: 1, Status: api.RevisionDeployed}, {Number: 2, Status: api.RevisionDeployed}}
	e.f.settings = api.GatewayConfig{Listeners: []api.Listener{{Name: "http", Port: 80, Protocol: "http"}, {Name: "pg", Port: 15432, Protocol: "tcp"}}}
	e.f.gatewayRevs = []api.GatewayRevision{{Revision: 1, Source: "listener add http"}, {Revision: 2, Source: "apply"}}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"status", ""}, "redis1 web1"},
		{[]string{"status", "w"}, "web1"},
		{[]string{"logs", "web1", ""}, "api web"},
		{[]string{"volume", "backup", "web1", ""}, "data"},
		{[]string{"rollback", "web1", ""}, "2 1"},
		{[]string{"events", ""}, "redis1 web1"},
		{[]string{"gateway", "rollback", ""}, "2 1"},
		{[]string{"gateway", "get", "--revision", ""}, "2 1"},
	} {
		if got := complete(tc.args...); got != tc.want {
			t.Errorf("complete %v: got %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestServerNotRunning(t *testing.T) {
	out, _, err := run(t, "--socket", filepath.Join(t.TempDir(), "none.sock"), "list")
	if err == nil || !strings.Contains(err.Error(), "karga-agent is not running") || !strings.Contains(err.Error(), "systemctl start karga-agent") {
		t.Fatalf("list without a server: %v\n%s", err, out)
	}
	// Package commands need no server.
	if _, _, err := run(t, "--socket", filepath.Join(t.TempDir(), "none.sock"), "lint", demo); err != nil {
		t.Fatalf("lint without a server: %v", err)
	}
}

func TestExitCodes(t *testing.T) {
	e := newCLIEnv(t)
	code := func(args ...string) int {
		t.Helper()
		_, err := e.run(args...)
		return ExitCode(err)
	}
	e.f.status = &api.StatusReport{Release: api.Release{Name: "r", Status: api.ReleaseDeployed},
		Resources: []api.ResourceStatus{{Kind: "Workload", Name: "web", Desired: "applied", Actual: "running", Health: "healthy"}}}
	if c := code("status", "r"); c != 0 {
		t.Fatalf("healthy status: %d", c)
	}
	e.f.status.Resources[0].Health = "unhealthy"
	if c := code("status", "r"); c != ExitUnhealthy {
		t.Fatalf("unhealthy status: %d", c)
	}
	// --watch ends as status does: unhealthy at its last refresh is exit 6, in text and -o json.
	if c := code("status", "r", "--watch", "--count", "1", "--interval", "1ms"); c != ExitUnhealthy {
		t.Fatalf("status --watch, unhealthy: %d", c)
	}
	if c := code("status", "r", "--watch", "--count", "1", "--interval", "1ms", "-o", "json"); c != ExitUnhealthy {
		t.Fatalf("status --watch -o json, unhealthy: %d", c)
	}
	for _, args := range [][]string{{"--watch", "--interval", "0"}, {"--watch", "--interval", "-1s"}, {"--count", "2"}} {
		if c := code(append([]string{"status", "r"}, args...)...); c != ExitUsage {
			t.Fatalf("status %v: %d", args, c)
		}
	}
	e.f.status.Resources[0].Health = "healthy"
	e.f.status.Resources = append(e.f.status.Resources, api.ResourceStatus{Kind: "Service", Name: "web", Desired: "applied", Actual: api.ActualNotRouted})
	if c := code("status", "r"); c != ExitUnhealthy {
		t.Fatalf("service routed nowhere: %d", c)
	}
	// A typo in a group's subcommand must not pass as done; nor a wrong strategy or log format.
	for _, args := range [][]string{{"status"}, {"list", "--nope"}, {"nope"}, {"gateway", "nope"}, {"get", "nope"},
		{"gateway", "listener", "nope"}, {"upgrade", "r", ".", "--strategy", "blue"}, {"list", "--log-format", "xml"}} {
		if c := code(args...); c != ExitUsage {
			t.Errorf("%v: %d, want %d", args, c, ExitUsage)
		}
	}
	e.f.err = fmt.Errorf("release x: %w", api.ErrNotFound)
	if c := code("list"); c != ExitNotFound {
		t.Fatalf("not found: %d", c)
	}
	e.f.err = fmt.Errorf("%w: busy", api.ErrConflict)
	if c := code("list"); c != ExitConflict {
		t.Fatalf("conflict: %d", c)
	}
	e.f.err = fmt.Errorf("%w: karga-agent does not know request field x; build karga and karga-agent with the same karga-sdk", api.ErrIncompatible)
	if c := code("list"); c != ExitUnavailable {
		t.Fatalf("incompatible: %d", c)
	}
	e.f.err = fmt.Errorf("%w: values: bad", api.ErrInvalid)
	if c := code("list"); c != ExitUsage {
		t.Fatalf("invalid request: %d", c)
	}
	// The client's own: it stopped waiting (Ctrl-C) while the server goes on.
	if err := fmt.Errorf("%w: %w", api.ErrDetached, context.Canceled); ExitCode(err) != ExitDetached || Hint(err) == "" {
		t.Fatalf("detached: %d %q", ExitCode(err), Hint(err))
	}
	e.f.err = errors.New("boom")
	if c := code("list"); c != ExitFailure {
		t.Fatalf("other failure: %d", c)
	}
	_, _, err := run(t, "--socket", filepath.Join(t.TempDir(), "none.sock"), "list")
	if c := ExitCode(err); c != ExitUnavailable {
		t.Fatalf("no server: %d", c)
	}
}

// Commands that delete data or expose services need --yes when nobody can be asked.
func TestConfirmations(t *testing.T) {
	e := newCLIEnv(t)
	e.f.result = installed()
	for _, args := range [][]string{
		{"uninstall", "r"},
		{"uninstall", "r", "--delete-volumes"},
		{"upgrade", "r", demo, "--delete-volumes"},
		{"rollback", "r", "--delete-volumes"},
	} {
		if _, err := e.run(args...); err == nil || !strings.Contains(err.Error(), "--yes") || ExitCode(err) != ExitUsage {
			t.Errorf("%v: want a refusal asking for --yes, got %v", args, err)
		}
		if _, err := e.run(append(args, "--yes")...); err != nil {
			t.Errorf("%v --yes: %v", args, err)
		}
	}
	// Nothing to confirm: a dry run.
	for _, args := range [][]string{{"uninstall", "r", "--dry-run"}, {"upgrade", "r", demo, "--delete-volumes", "--dry-run"}} {
		if _, err := e.run(args...); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// Every command speaks json and yaml; streams write one document per item.
func TestStructuredOutput(t *testing.T) {
	e := newCLIEnv(t)
	e.f.status = &api.StatusReport{Release: api.Release{Name: "r", Status: api.ReleaseDeployed}}
	e.f.ops = []api.Operation{{ID: 2, Release: "r", Type: "upgrade"}, {ID: 1, Release: "r", Type: "install"}}
	for _, args := range [][]string{
		{"pause", "r"}, {"resume", "r"}, {"uninstall", "r", "--yes"},
		{"status", "r"}, {"events", "r"}, {"template", "web", demo}, {"show", "readme", demo},
	} {
		out, err := e.run(append(args, "-o", "json")...)
		var v any
		if err != nil || json.Unmarshal([]byte(out), &v) != nil {
			t.Errorf("%v -o json: %v\n%s", args, err, out)
		}
		out, err = e.run(append(args, "-o", "yaml")...)
		if err != nil || yaml.Unmarshal([]byte(out), &v) != nil || strings.HasPrefix(out, "{") {
			t.Errorf("%v -o yaml: %v\n%s", args, err, out)
		}
	}
	// --watch: one JSON document per line, nothing else.
	out := e.mustRun("status", "r", "--watch", "--count", "2", "--interval", "1ms", "-o", "json")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		t.Fatalf("status --watch -o json:\n%s", out)
	}
	for _, l := range lines {
		var rep api.StatusReport
		if err := json.Unmarshal([]byte(l), &rep); err != nil || rep.Release.Name != "r" {
			t.Fatalf("line %q: %v", l, err)
		}
	}
	// events: oldest first.
	var ops []api.Operation
	if err := json.Unmarshal([]byte(e.mustRun("events", "r", "-o", "json")), &ops); err != nil || ops[0].ID != 1 {
		t.Fatalf("events order: %+v %v", ops, err)
	}
}

// gateway diff shows what a document changes; apply asks for a risk and applies it; problems stop
// both (exit 2); get prints the document; rollback applies an earlier revision.
func TestGatewayDocuments(t *testing.T) {
	e := newCLIEnv(t)
	file := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(file, []byte("DOC"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.f.gatewayPlan = api.GatewayPlan{Changes: []api.GatewayChange{
		{Kind: "listener", Name: "web", Action: "change", Fields: []string{"timeout: - -> 30s"}},
		{Kind: "listener", Name: "api", Action: "add", Fields: []string{"port: 8081", "protocol: http"}},
	}, Revision: 6}
	if out := e.mustRun("gateway", "diff", "-f", file); !strings.Contains(out, "~ listener web: timeout: - -> 30s") || !strings.Contains(out, "+ listener api: port: 8081, protocol: http") {
		t.Fatalf("diff:\n%s", out)
	}
	if out := e.mustRun("gateway", "apply", "-f", file); !strings.Contains(out, "gateway settings applied (revision 7)") || !slices.Contains(e.f.calls, "apply apply DOC") {
		t.Fatalf("apply: %s %v", out, e.f.calls)
	}
	if e.f.gatewayApply.ExpectRevision != 6 { // the server refuses it on settings changed since (SC-16)
		t.Fatalf("apply expects revision %d, want the diff's 6", e.f.gatewayApply.ExpectRevision)
	}
	e.f.calls = nil
	e.f.gatewayPlan.Risk = "this removes listener spare"
	if _, err := e.run("gateway", "apply", "-f", file); err == nil || slices.Contains(e.f.calls, "apply apply DOC") {
		t.Fatalf("a risk without --yes: %v %v", err, e.f.calls)
	}
	e.mustRun("gateway", "apply", "-f", file, "--yes")
	// -o json is one document: the plan and the revision (SC-08).
	var applied struct {
		Plan     api.GatewayPlan     `json:"plan"`
		Revision api.GatewayRevision `json:"revision"`
	}
	if out := e.mustRun("gateway", "apply", "-f", file, "--yes", "-o", "json"); json.Unmarshal([]byte(out), &applied) != nil ||
		applied.Revision.Revision != 7 || len(applied.Plan.Changes) == 0 {
		t.Fatalf("apply -o json:\n%s", out)
	}
	e.f.gatewayPlan.Problems = []string{"listener web is used by site/web; remove those exposures first"}
	e.f.calls = nil
	if _, err := e.run("gateway", "apply", "-f", file, "--yes"); ExitCode(err) != 2 || slices.Contains(e.f.calls, "apply apply DOC") {
		t.Fatalf("problems: exit %d %v", ExitCode(err), e.f.calls)
	}
	if _, err := e.run("gateway", "apply"); err == nil {
		t.Fatal("apply without -f")
	}
	e.f.gatewayPlan = api.GatewayPlan{}
	if out := e.mustRun("gateway", "diff", "-f", file); !strings.Contains(out, "no changes") {
		t.Fatalf("no changes:\n%s", out)
	}

	if out := e.mustRun("gateway", "get"); !strings.HasPrefix(out, "apiVersion: karga.io/v1alpha1\nkind: Gateway") {
		t.Fatalf("get:\n%s", out)
	}
	if out := e.mustRun("gateway", "get", "-o", "json"); !strings.Contains(out, `"accessLog": true`) {
		t.Fatalf("get -o json:\n%s", out)
	}
	e.f.gatewayRevs = []api.GatewayRevision{{Revision: 3, Source: "apply", Actor: "alice"}, {Revision: 4, Source: "listener add pg"}}
	if out := e.mustRun("gateway", "history"); !strings.Contains(out, "4 (in force)") || !strings.Contains(out, "alice") {
		t.Fatalf("history:\n%s", out)
	}
	e.f.calls = nil
	e.f.gatewayPlan = api.GatewayPlan{Changes: []api.GatewayChange{{Kind: "accessLog", Action: "change", Fields: []string{"off -> on"}}}}
	e.mustRun("gateway", "rollback")
	if !slices.Contains(e.f.calls, "export 3") || !slices.ContainsFunc(e.f.calls, func(c string) bool { return strings.HasPrefix(c, "apply rollback 3 ") }) {
		t.Fatalf("rollback: %v", e.f.calls)
	}
	e.f.gatewayRevs = e.f.gatewayRevs[1:]
	if _, err := e.run("gateway", "rollback"); err == nil {
		t.Fatal("rollback without an earlier revision")
	}
}

// gateway edit opens the document in the editor; a document with problems opens again with them
// on top; saving without a change gives up.
func TestGatewayEdit(t *testing.T) {
	e := newCLIEnv(t)
	dir := t.TempDir()
	editor := filepath.Join(dir, "editor.sh")
	// Run 1 writes "accessLog: bad"; run 2 records what it saw, then (if fix exists) fixes it.
	script := `n=$(cat "$D/count" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$D/count"
if [ $n = 1 ]; then sed -i.bak 's/accessLog: true/accessLog: bad/' "$1"; exit; fi
cp "$1" "$D/seen"
if [ -e "$D/fix" ]; then sed -i.bak 's/accessLog: bad/accessLog: false/' "$1"; fi`
	if err := os.WriteFile(editor, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("D", dir)
	t.Setenv("KARGA_EDITOR", "sh "+editor)
	e.f.gatewayDiff = func(content string) api.GatewayPlan {
		if strings.Contains(content, "accessLog: bad") {
			return api.GatewayPlan{Problems: []string{"spec.accessLog: cannot unmarshal bad"}}
		}
		return api.GatewayPlan{Changes: []api.GatewayChange{{Kind: "accessLog", Action: "change", Fields: []string{"on -> off"}}}}
	}

	// Problems, then fixed: the second run sees them on top; the fixed document is applied.
	if err := os.WriteFile(filepath.Join(dir, "fix"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := e.mustRun("gateway", "edit"); !strings.Contains(out, "gateway settings applied (revision 7)") {
		t.Fatalf("edit:\n%s", out)
	}
	diffs := 0
	for _, c := range e.f.calls {
		if strings.HasPrefix(c, "diff ") {
			diffs++
		}
	}
	if diffs != 2 { // the document with problems, then the fixed one: each asked once
		t.Fatalf("edit asked for %d diffs: %v", diffs, e.f.calls)
	}
	seen, _ := os.ReadFile(filepath.Join(dir, "seen"))
	if !strings.HasPrefix(string(seen), "# problem: spec.accessLog: cannot unmarshal bad\n") {
		t.Fatalf("the second run must show the problems on top:\n%s", seen)
	}
	if !slices.ContainsFunc(e.f.calls, func(c string) bool {
		return strings.HasPrefix(c, "apply edit ") && strings.Contains(c, "accessLog: false") && !strings.Contains(c, "# problem")
	}) {
		t.Fatalf("applied: %v", e.f.calls)
	}

	// Problems, then saved unchanged: given up, the file is kept.
	_ = os.Remove(filepath.Join(dir, "fix"))
	_ = os.Remove(filepath.Join(dir, "count"))
	_, err := e.run("gateway", "edit")
	if err == nil || !strings.Contains(err.Error(), "your changes are in") {
		t.Fatalf("given up: %v", err)
	}
	kept := strings.Fields(strings.SplitN(err.Error(), "your changes are in ", 2)[1])[0]
	if _, serr := os.Stat(kept); serr != nil {
		t.Fatalf("kept file: %v", serr)
	}
	_ = os.Remove(kept)

	// Nothing changed at all.
	t.Setenv("KARGA_EDITOR", "true")
	if out := e.mustRun("gateway", "edit"); !strings.Contains(out, "edit cancelled, no changes") {
		t.Fatalf("no change:\n%s", out)
	}
}

// Text karga-agent sent is shown with its control characters escaped: an escape sequence in an
// error or an event cannot rewrite the terminal (SC-21).
func TestServerTextIsPrintable(t *testing.T) {
	if got := output.Printable("bad\x1b[2J\x07name\nnext\tcol"); got != `bad\x1b[2J\x07name`+"\nnext\tcol" {
		t.Fatalf("Printable: %q", got)
	}
	e := newCLIEnv(t)
	e.f.recon = &api.ReconcileResult{Release: "r", Actions: []api.Step{{Kind: "Workload", Name: "web", Action: "start", Status: "failed", Error: "boom\x1b]0;pwned\x07"}}}
	out, _ := e.run("reconcile", "r")
	if strings.ContainsRune(out, 0x1b) || !strings.Contains(out, `boom\x1b]0;pwned\x07`) {
		t.Fatalf("reconcile output: %q", out)
	}
}

// events -f shows an operation it showed running once more when it ends, and every operation that
// began meanwhile, however many: it asks from the oldest one still running, newest first.
func TestEventsFollowShowsTheEnd(t *testing.T) {
	e := newCLIEnv(t)
	followEvery = time.Millisecond
	t.Cleanup(func() { followEvery = 2 * time.Second })
	op := func(id int64, status api.OperationStatus) api.Operation {
		return api.Operation{ID: id, Release: "r", Type: "upgrade", Status: status}
	}
	var asked []int64
	turn := 0
	e.f.eventsFn = func(req api.EventsRequest) ([]api.Operation, error) {
		asked = append(asked, req.AfterID)
		turn++
		switch turn {
		case 1: // the first page: 2 ended, 3 running
			return []api.Operation{op(3, "running"), op(2, "succeeded")}, nil
		case 2: // 3 ended, and 150 more began (newest first)
			out := []api.Operation{}
			for id := int64(153); id >= 4; id-- {
				out = append(out, op(id, "succeeded"))
			}
			return append(out, op(3, "failed")), nil
		}
		return nil, errors.New("done")
	}
	out, _ := e.run("events", "r", "-f", "-o", "json")
	if len(asked) < 2 || asked[1] != 2 { // from the oldest one still running (3)
		t.Fatalf("asked after %v", asked)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var ends, news int
	for _, l := range lines {
		var o api.Operation
		if err := json.Unmarshal([]byte(l), &o); err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
		switch {
		case o.ID == 3 && o.Status == "failed":
			ends++
		case o.ID > 3:
			news++
		}
	}
	if ends != 1 || news != 150 {
		t.Fatalf("end shown %d times, %d new operations:\n%s", ends, news, out)
	}
}

// A timeout of a command bounded by --request-timeout that changes something may come after
// karga-agent applied it: exit 7 and how to check. A timed read stays exit 3.
func TestTimedMutationTimeout(t *testing.T) {
	e := newCLIEnv(t)
	e.f.delay = 300 * time.Millisecond
	for _, args := range [][]string{{"pause", "r"}, {"resume", "r"}} {
		_, err := e.run(append(args, "--request-timeout", "50ms")...)
		if c := ExitCode(err); c != ExitDetached || !strings.Contains(err.Error(), "may have applied it") || Hint(err) != "" {
			t.Fatalf("%v: exit %d, %v, hint %q", args, c, err, Hint(err))
		}
	}
	e.f.slow = 300 * time.Millisecond
	if _, err := e.run("list", "--request-timeout", "50ms"); ExitCode(err) != ExitUnavailable {
		t.Fatalf("list: exit %d", ExitCode(err))
	}
}

// logs takes a release, or --gateway without one; -o does not apply to the containers' lines.
func TestLogsArgs(t *testing.T) {
	e := newCLIEnv(t)
	e.f.logs = "line\n"
	for _, args := range [][]string{{"logs", "--gateway"}, {"logs", "r"}, {"logs", "r", "web", "--tail", "5"}, {"logs", "r", "--proxy"}} {
		if out, err := e.run(args...); err != nil || out != "line\n" {
			t.Fatalf("%v: %q %v", args, out, err)
		}
	}
	for _, args := range [][]string{{"logs"}, {"logs", "r", "--gateway"}, {"logs", "r", "-o", "json"}} {
		if _, err := e.run(args...); ExitCode(err) != ExitUsage {
			t.Fatalf("%v: exit %d (%v)", args, ExitCode(err), err)
		}
	}
}

// exec without a command opens a shell, which needs a terminal: without one it is a usage error.
func TestExecShellNeedsATerminal(t *testing.T) {
	e := newCLIEnv(t)
	_, err := e.run("exec", "r", "web")
	if ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "-t needs a terminal") {
		t.Fatalf("exec without a command, no terminal: exit %d (%v)", ExitCode(err), err)
	}
}

// karga exec exits with the command's code (at most 255), and 125 when it could not run it: the
// command's 1 to 7 are its own, not karga's (SC-18).
func TestExecExitCodes(t *testing.T) {
	e := newCLIEnv(t)
	for code, want := range map[int]int{0: 0, 3: 3, 300: 255} {
		e.f.exitCode = code
		if _, err := e.run("exec", "r", "web", "--", "true"); ExitCode(err) != want {
			t.Fatalf("command exit %d: karga exit %d (%v), want %d", code, ExitCode(err), err, want)
		}
	}
	e.f.exitCode, e.f.err = 0, errors.New("no such workload")
	if _, err := e.run("exec", "r", "web", "--", "true"); ExitCode(err) != ExitExec {
		t.Fatalf("exec that did not run: exit %d (%v)", ExitCode(err), err)
	}
	if _, _, err := run(t, "exec", "r", "web", "--", "true"); ExitCode(err) != ExitExec { // no karga-agent
		t.Fatalf("exec without karga-agent: exit %d (%v)", ExitCode(err), err)
	}
	if h := Hint(fmt.Errorf("x: %w", api.ErrDisconnected)); !strings.Contains(h, "resumes when it starts again") {
		t.Fatalf("hint after a disconnect: %q", h)
	}
}

// ExitCode maps each kind of failure to the code USAGE documents.
func TestExitCodeTable(t *testing.T) {
	for err, want := range map[error]int{
		nil:                                              0,
		errors.New("boom"):                               ExitFailure,
		usageError{errors.New("x")}:                      ExitUsage,
		fmt.Errorf("x: %w", api.ErrInvalid):              ExitUsage,
		fmt.Errorf("x: %w", api.ErrNotRunning):           ExitUnavailable,
		fmt.Errorf("x: %w", api.ErrIncompatible):         ExitUnavailable,
		fmt.Errorf("x: %w", api.ErrDisconnected):         ExitUnavailable, // a stream that went away
		fmt.Errorf("x: %w", context.DeadlineExceeded):    ExitUnavailable,
		fmt.Errorf("x: %w", api.ErrNotFound):             ExitNotFound,
		fmt.Errorf("x: %w", api.ErrConflict):             ExitConflict,
		&ExitCodeError{Code: ExitUnhealthy}:              ExitUnhealthy,
		fmt.Errorf("x: %w", api.ErrDetached):             ExitDetached,
		execFailed{fmt.Errorf("x: %w", api.ErrNotFound)}: ExitExec,
		fmt.Errorf("x: %w", api.ErrUnavailable):          ExitUnavailable, // karga-agent cannot reach Docker
		fmt.Errorf("x: %w", fs.ErrPermission):            ExitUnavailable, // the socket refused this user
		fmt.Errorf("x: %w", api.ErrPermission):           ExitFailure,
		fmt.Errorf("x: %w", api.ErrNotReady):             ExitFailure,
	} {
		if got := ExitCode(err); got != want {
			t.Errorf("%v: %d, want %d", err, got, want)
		}
	}
}

// A hint follows the error's reason.
func TestHintByReason(t *testing.T) {
	for reason, want := range map[api.Reason]string{
		api.ReasonLocked:      "another operation works on the release",
		api.ReasonExists:      "karga upgrade changes it",
		api.ReasonPortInUse:   "holds the port",
		api.ReasonInterrupted: "", // karga-agent's message says what to do
	} {
		err := &api.Error{Kind: api.ErrConflict, Code: "conflict", Reason: reason, Message: "x"}
		if got := Hint(err); want == "" && got != "" || !strings.Contains(got, want) {
			t.Errorf("%s: hint %q, want %q", reason, got, want)
		}
	}
	if got := Hint(fmt.Errorf("x: %w", api.ErrUnavailable)); !strings.Contains(got, "Docker") {
		t.Errorf("unavailable: %q", got)
	}
}

// The gateway settings change through the document only (API 5): the commands that changed one
// setting are gone, and a listener the document opens to other machines needs --yes in a script.
func TestGatewayChangesThroughTheDocument(t *testing.T) {
	e := newCLIEnv(t)
	for _, args := range [][]string{{"gateway", "listener", "add", "pg"}, {"gateway", "set", "listen", "0.0.0.0"}, {"gateway", "set", "access-log", "on"}} {
		if _, err := e.run(args...); ExitCode(err) != ExitUsage {
			t.Errorf("%v: exit %d, %v", args, ExitCode(err), err)
		}
	}
	file := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(file, []byte("DOC"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.f.gatewayPlan = api.GatewayPlan{Changes: []api.GatewayChange{{Kind: "listener", Name: "pg", Action: "add"}},
		Risk: "listener pg opens 0.0.0.0:5432 to other machines"}
	if _, err := e.run("gateway", "apply", "-f", file); ExitCode(err) != ExitUsage ||
		!strings.Contains(err.Error(), "Listener pg opens 0.0.0.0:5432 to other machines; pass --yes") {
		t.Fatalf("apply without --yes: exit %d, %v", ExitCode(err), err)
	}
	e.mustRun("gateway", "apply", "-f", file, "--yes")
	if !e.f.gatewayApply.Confirmed {
		t.Fatal("apply --yes was not confirmed")
	}
}
