# git-timeline

A fast Go CLI (zero external Go dependencies) for visualizing Git commit activity timelines in your terminal, with built-in timestamp normalization utilities.

```text
git-timeline v0.2.0  my-project (main)
Window: 2026-11-30 00:00 .. 2026-12-26 21:15 (4 ISO weeks) [UTC]   Author: all authors
  Commits: 42 (14 active days, 3.0/day)   Lines: +2.4k / -680   Peak: Wed 21:00

Activity (+added & -removed | commits)
   +840 ┤       ▃▄                ██ ├ 6
        │    ▆▅ ██          ▂▃    ██ │
        │ ▃▂ ██ ██    ▂▂    ██ ▆▅ ██ │
      + │ ██ ██ ██    ██    ██ ██ ██ │
      0 ┼ ── ── ── ── ── ── ── ── ── ┘ 0
      - │ █  ▀  █     ▔     ▀  ▀  █
        │ ▀     █                 █
   -310 ┤       ▔                 ▀
          11-30      12-13      12-26

Top Committers
  Alex Svetkin        ████████████   28 (67%)  +1.8k / -490
  Jane Doe            ██████         14 (33%)  +610 / -190
```

## Installation

Requires `git` installed and available on your `PATH`.

### Pre-built binaries (Linux & macOS)

Install the latest release into `~/.local/bin` in one command:

```bash
mkdir -p ~/.local/bin && curl -fsSL "https://github.com/whisk/git-timeline/releases/latest/download/git-timeline_$(uname -s)_$(uname -m).tar.gz" | tar -xz -C ~/.local/bin git-timeline
```

Or download an archive manually (`Darwin_arm64` for macOS Apple Silicon, `Darwin_x86_64` for macOS Intel, `Linux_x86_64`, or `Linux_aarch64`) from [GitHub Releases](https://github.com/whisk/git-timeline/releases), extract `git-timeline`, and place it somewhere on your `PATH`.

### With Go

```bash
go install github.com/whisk/git-timeline@latest
```

### From source

```bash
git clone https://github.com/whisk/git-timeline.git
cd git-timeline
go build -o ~/.local/bin/git-timeline .
```

Once `git-timeline` is on your `PATH`, Git automatically exposes it as a subcommand so you can run either `git-timeline` or `git timeline` inside any repository.

## Usage

### Timeline statistics (default)

Chart width adapts automatically to your terminal (falling back to a compact `<40`-column chart when piped or non-interactive).

```bash
# Show combined activity chart (+added, commits, -removed) and top committers (last 4 ISO weeks)
git timeline

# Scan this week only, or an explicit date range
git timeline --weeks 1
git timeline --since 2026-10-01 --until 2026-12-31

# Filter by a specific author (hides Top Committers breakdown)
git timeline --author you@example.com

# Render in a specific IANA timezone or disable ANSI colors
git timeline --tz Europe/London --no-color
```

### Timestamp normalization (optional)

For repositories where you want commit timestamps normalized outside a configured quiet window (for example, privacy normalization on local branches before publishing), pass `--normalize`:

```bash
# Preview planned changes (default: last 4 ISO weeks, git user.email) without modifying history
git timeline --normalize --dry-run

# Scope to the current week only
git timeline --normalize --weeks 1 --dry-run

# Apply normalization (prompts for confirmation; creates a backup ref automatically)
git timeline --normalize

# Apply non-interactively
git timeline --normalize -y
```

Normalization safety defaults:
- Scans the last **4 ISO weeks** (`--weeks 4`, starting Monday `00:00`) unless `--weeks` or `--since`/`--until` is specified, and targets your `git config user.email` unless `--author` is set.
- Deterministic placement: `--dry-run` produces the exact timestamps that apply will write, preserving chronological order and same-day boundaries.
- Refuses to rewrite commits already reachable from `refs/remotes/*` or a detached `HEAD` unless `--force` is passed.
- Verifies that the rewritten `HEAD` tree is byte-for-byte identical before updating the branch ref, and stores a backup ref at `refs/original/timeline/<branch>-<timestamp>`.

To undo a normalization run:

```bash
git reset --hard refs/original/timeline/<branch>-<timestamp>
```

## Flags

| Flag | Default | Description |
| --- | --- | --- |
| `--repo` | `.` | Path to target git repository |
| `--weeks` | `4` | Number of ISO weeks to scan starting Monday (`1` = this week, `2` = this + previous; exclusive with `--since`/`--until`) |
| `--since` | — | Start of scan window (`YYYY-MM-DD` or `YYYY-MM-DD HH:MM`; exclusive with `--weeks`) |
| `--until` | now | End of scan window (`YYYY-MM-DD` or `YYYY-MM-DD HH:MM`; exclusive with `--weeks`) |
| `--author` | all (stats) / `user.email` (normalize) | Filter commits by author email |
| `--top` | `5` | Maximum number of top committers to display when `--author` is not set |
| `--tz` | Local | IANA timezone override (e.g., `Europe/London`, `America/New_York`) |
| `--no-color` | `false` | Disable ANSI color output (also respects `NO_COLOR`) |
| `--normalize` | `false` | Normalize commit timestamps outside the configured quiet window |
| `-n, --dry-run` | `false` | Preview normalization without modifying git history |
| `-y, --yes, --non-interactive` | `false` | Skip confirmation prompt when applying normalization |
| `--window-start` | `08:00` | Start of quiet window for normalization (`HH:MM`) |
| `--window-end` | `20:00` | End of quiet window for normalization (`HH:MM`) |
| `--exclude-dates` | `12-25,01-01` | Comma-separated excluded dates (`MM-DD` or `YYYY-MM-DD`) |
| `--exclude-date` | — | Repeatable extra excluded date (`MM-DD` or `YYYY-MM-DD`) |
| `-f, --force` | `false` | Allow rewriting already-pushed commits or detached `HEAD` |
| `--no-backup` | `false` | Skip creating `refs/original/timeline/...` backup ref |
| `-v, --verbose` | `false` | Show untouched commits in normalization output |
| `--version` | `false` | Print version and exit |

## License

[MIT](LICENSE)
