# Changelog

All notable changes are listed here, newest first ([Keep a Changelog](https://keepachangelog.com)).
There are no releases or versions until the first release (D50 in karga-agent's decisions);
changes go under Unreleased. The history before it is in git.

## [Unreleased]

The karga CLI before its first release: the client of karga-agent.

- **Packages without karga-agent:** `create`, `lint`, `template` and `show`.
- **Releases:** `install`, `upgrade`, `rollback`, `uninstall`, with plans (`--dry-run`,
  `--verbose`, which lists unchanged resources on one line), confirmations and progress; `history`, `list`, `status` (`--watch`), `diff`,
  `get`, `events`, `logs`, `exec`, `reconcile`, `pause` and `resume`.
- **The host gateway:** `gateway status`, `get`, `diff`, `apply`, `edit`, `history`, `rollback`
  and `listener list`.
- **Volumes:** `volume backup`, `restore` and `undo-restore`.
- **Output:** tables with colored states, JSON and YAML (`-o`); exit codes scripts may rely on
  (USAGE.md); shell completion.
- **Install:** `make dist` and `scripts/install.sh`, checked against `checksums.txt`. Build karga
  and karga-agent with the same karga-sdk: the API has no version.
- **Code layout:** commands in `internal/cli`, presentation in `internal/output`. A command's RunE only
  checks its flags and calls a method; `golangci-lint` keeps functions within cognitive complexity
  15, nesting 6 and 60 lines or 40 statements.
