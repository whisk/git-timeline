# AGENTS.md

Guidance for AI coding agents working in `github.com/whisk/git-timeline`.

## Project Overview

`git-timeline` is a standalone Go CLI (`go 1.24`, standard library only; invokes the system `git` binary on `PATH` via `os/exec`) for inspecting and visualizing Git commit activity timelines in the terminal (compact vertical combined flamegraph-style activity chart of added/removed lines and commits, top committers, and summary metrics).

## Codebase Layout

- `main.go` — CLI flag parsing, mode dispatch, formatting, interactive confirmation, and exit codes (`0` ok, `1` runtime/git/abort error, `2` flag/input error).
- `stats.go` — `ComputeTimelineStats` and `RenderTimelineStats` (pure aggregation, adaptive time bucketing, vertical combined `+added` / `commits` / `-removed` chart, top committers, and optional ANSI color).
- `term.go`, `term_linux.go`, `term_darwin.go`, `term_other.go` — Zero-dependency terminal column width autodetection (`TIOCGWINSZ` ioctl + `$COLUMNS` + compact `<40`-column fallback).
- `schedule.go` — Pure, deterministic timestamp planning (`PlanSchedule`, `placeBatch`, `DateExclusionSet`, `ScheduleConfig`).
- `git.go` — Low-level Git plumbing wrapper (`GitRepo`): commit and `--numstat` loading, remote-ref checks, in-progress operation checks, minimal subgraph topological sort, raw commit object handling (`rewriteRawCommit`), tree verification, backup ref creation (`refs/original/timeline/...`), and atomic CAS `update-ref`.
- `timeline_test.go` — Unit tests and end-to-end Git repository tests.
- `.github/workflows/ci.yml` — Runs `go vet` and `go test -race` on Linux and macOS.
- `.github/workflows/release.yml` — Cross-compiles `linux`/`darwin` (`amd64`/`arm64`) `.tar.gz` releases + `checksums.txt` on `v*` tags.

## Engineering Conventions

- **Zero external Go dependencies**: Keep `go.mod` free of third-party packages unless explicitly requested; interact with repositories through the `git` CLI (`os/exec`) in `git.go`.
- **Keep public copy focused**: User-facing CLI help, flag names, output labels, comments, and docs should stay concise and focused on commit timeline analytics.
- **Preserve safety invariants**:
  - Default execution must remain strictly read-only.
  - `--dry-run` must never mutate refs or objects and must produce timestamps identical to applying.
  - `ApplyPlan` must verify `oldHead^{tree} == newHead^{tree}` before updating refs, create a backup ref unless `--no-backup` is passed, and refuse to rewrite pushed commits or detached `HEAD` without `--force`.
  - Keep `runCLI` testable via injected `stdin`, `stdout`, `stderr`, and `nowFn`.
- **Keep scheduling deterministic**: Any jitter or tie-breaking in `schedule.go` must derive deterministically from commit hashes (`detUnit`), never `math/rand` with a time seed.

## Verification

Run before committing or opening a PR:

```bash
go vet ./...
go test -race -v ./...
go build -o /tmp/git-timeline .
```

## Releases

Tagging and pushing a semantic version triggers `.github/workflows/release.yml` to build and publish Linux and macOS (`amd64` + `arm64`) archives with SHA-256 checksums:

```bash
git tag v0.2.0
git push origin v0.2.0
```
