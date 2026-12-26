package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// version can be overridden at build time via -ldflags "-X main.version=...".
var version = "0.2.0"

func displayVersion() string {
	v := strings.TrimSpace(version)
	if v == "" {
		return "v0.2.0"
	}
	if !strings.HasPrefix(v, "v") {
		return "v" + v
	}
	return v
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string {
	return strings.Join(*s, ",")
}

func (s *stringSliceFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			*s = append(*s, part)
		}
	}
	return nil
}

type cliOptions struct {
	repoPath       string
	showVersion    bool
	noColor        bool
	weeks          int
	weeksSet       bool
	topAuthors     int
	normalize      bool
	dryRun         bool
	nonInteractive bool
	force          bool
	author         string
	sinceStr       string
	untilStr       string
	windowStartStr string
	windowEndStr   string
	excludeStr     string
	excludeDates   stringSliceFlag
	tzName         string
	noBackup       bool
	verbose        bool
}

func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, time.Now))
}

func runCLI(args []string, stdin io.Reader, stdout, stderr io.Writer, nowFn func() time.Time) int {
	var opts cliOptions
	fs := flag.NewFlagSet("git-timeline", flag.ContinueOnError)
	fs.SetOutput(stderr)

	fs.StringVar(&opts.repoPath, "repo", ".", "Path to git repository")
	fs.BoolVar(&opts.showVersion, "version", false, "Print version and exit")
	fs.BoolVar(&opts.noColor, "no-color", false, "Disable ANSI color output")
	fs.IntVar(&opts.weeks, "weeks", 4, "Number of ISO weeks to scan starting Monday (1 = this week, 2 = this + previous; exclusive with --since/--until)")
	fs.IntVar(&opts.topAuthors, "top", 5, "Maximum number of top committers to display when --author is not set")
	fs.StringVar(&opts.author, "author", "", "Filter commits by author email (default: all in stats, git user.email in --normalize)")
	fs.StringVar(&opts.sinceStr, "since", "", "Start of scan window (YYYY-MM-DD or 'YYYY-MM-DD HH:MM'; exclusive with --weeks)")
	fs.StringVar(&opts.untilStr, "until", "", "End of scan window (YYYY-MM-DD or 'YYYY-MM-DD HH:MM'; exclusive with --weeks)")
	fs.StringVar(&opts.tzName, "tz", "", "IANA timezone name (e.g. Europe/London, America/New_York; default: local)")

	// Timestamp normalization options.
	fs.BoolVar(&opts.normalize, "normalize", false, "Normalize commit timestamps outside the configured quiet window")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "Preview planned timestamp normalization without modifying history")
	fs.BoolVar(&opts.dryRun, "n", false, "Alias for --dry-run")
	fs.BoolVar(&opts.nonInteractive, "non-interactive", false, "Skip confirmation prompt when applying normalization")
	fs.BoolVar(&opts.nonInteractive, "y", false, "Alias for --non-interactive")
	fs.BoolVar(&opts.nonInteractive, "yes", false, "Alias for --non-interactive")
	fs.BoolVar(&opts.force, "force", false, "Allow rewriting already-pushed commits or detached HEAD")
	fs.BoolVar(&opts.force, "f", false, "Alias for --force")
	fs.StringVar(&opts.windowStartStr, "window-start", "08:00", "Start of quiet window for normalization (HH:MM)")
	fs.StringVar(&opts.windowEndStr, "window-end", "20:00", "End of quiet window for normalization (HH:MM)")
	fs.StringVar(&opts.excludeStr, "exclude-dates", "12-25,01-01", "Comma-separated excluded dates (MM-DD or YYYY-MM-DD; empty to disable)")
	fs.Var(&opts.excludeDates, "exclude-date", "Additional excluded date (MM-DD or YYYY-MM-DD; repeatable)")
	fs.BoolVar(&opts.noBackup, "no-backup", false, "Skip creating refs/original/timeline/<branch>-<ts> backup ref")
	fs.BoolVar(&opts.verbose, "verbose", false, "Show untouched commits in normalization output")
	fs.BoolVar(&opts.verbose, "v", false, "Alias for --verbose")

	fs.Usage = func() {
		fmt.Fprintf(stderr, `git-timeline %s — commit activity timelines and timestamp utilities for Git

Usage:
  git-timeline [flags]

By default, prints a compact vertical activity chart (+added lines, commits,
-removed lines) and top committers on the current branch.

Flags:
`, displayVersion())
		fs.PrintDefaults()
		fmt.Fprintf(stderr, `
Examples:
  git-timeline                                 Show commit timeline stats (last 4 ISO weeks)
  git-timeline --weeks 1                       Show timeline stats for the current ISO week
  git-timeline --since 2026-01-01              Show timeline stats since a specific date
  git-timeline --author you@example.com        Filter commits by author email
  git-timeline --normalize --dry-run           Preview timestamp normalization
  git-timeline --normalize                     Normalize timestamps (prompts before applying)
`)
	}

	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}

	fs.Visit(func(f *flag.Flag) {
		if f.Name == "weeks" {
			opts.weeksSet = true
		}
	})

	if opts.showVersion {
		fmt.Fprintf(stdout, "git-timeline %s\n", displayVersion())
		return 0
	}

	if opts.topAuthors < 1 {
		fmt.Fprintf(stderr, "error: --top must be at least 1 (got %d)\n", opts.topAuthors)
		return 2
	}

	loc := time.Local
	if opts.tzName != "" {
		loaded, err := time.LoadLocation(opts.tzName)
		if err != nil {
			fmt.Fprintf(stderr, "error: invalid timezone %q: %v\n", opts.tzName, err)
			return 2
		}
		loc = loaded
	}

	now := nowFn().In(loc)

	sel, err := resolveSelection(opts, loc, now)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}

	cfg, err := buildScheduleConfig(opts, loc, now)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}

	if opts.normalize {
		return runNormalize(opts, sel, cfg, loc, now, stdin, stdout, stderr)
	}
	if opts.dryRun {
		fmt.Fprintf(stderr, "error: --dry-run is only used with --normalize\n")
		return 2
	}

	return runStats(opts, sel, cfg, loc, now, stdout, stderr)
}

func buildScheduleConfig(opts cliOptions, loc *time.Location, now time.Time) (ScheduleConfig, error) {
	wsH, wsM, err := parseHHMM(opts.windowStartStr)
	if err != nil {
		return ScheduleConfig{}, fmt.Errorf("--window-start: %w", err)
	}
	weH, weM, err := parseHHMM(opts.windowEndStr)
	if err != nil {
		return ScheduleConfig{}, fmt.Errorf("--window-end: %w", err)
	}
	if wsH*60+wsM >= weH*60+weM {
		return ScheduleConfig{}, fmt.Errorf("--window-start (%s) must be earlier than --window-end (%s)", opts.windowStartStr, opts.windowEndStr)
	}
	if weH*60+weM >= 23*60+59 {
		return ScheduleConfig{}, fmt.Errorf("--window-end (%s) must leave room before 23:59", opts.windowEndStr)
	}

	var excludedEntries []string
	if strings.TrimSpace(opts.excludeStr) != "" {
		for _, p := range strings.Split(opts.excludeStr, ",") {
			if s := strings.TrimSpace(p); s != "" {
				excludedEntries = append(excludedEntries, s)
			}
		}
	}
	excludedEntries = append(excludedEntries, opts.excludeDates...)
	excludedDates, err := ParseExcludedDates(excludedEntries)
	if err != nil {
		return ScheduleConfig{}, err
	}

	return ScheduleConfig{
		Location:        loc,
		Now:             now,
		WindowStartHour: wsH,
		WindowStartMin:  wsM,
		WindowEndHour:   weH,
		WindowEndMin:    weM,
		ExcludedDates:   excludedDates,
	}, nil
}

type selectionFilter struct {
	since        time.Time
	hasSince     bool
	until        time.Time
	windowDesc   string
	targetAuthor string
	authorDesc   string
	maxWeeks     int
}

func resolveSelection(opts cliOptions, loc *time.Location, now time.Time) (selectionFilter, error) {
	var sel selectionFilter
	hasSince := opts.sinceStr != ""
	hasUntil := opts.untilStr != ""

	if opts.weeksSet && (hasSince || hasUntil) {
		return sel, fmt.Errorf("--weeks cannot be combined with --since or --until")
	}

	if hasSince || hasUntil {
		var err error
		if hasSince {
			sel.since, err = parseDateTime(opts.sinceStr, loc, false)
			if err != nil {
				return sel, fmt.Errorf("--since: %w", err)
			}
			sel.hasSince = true
		}
		if hasUntil {
			sel.until, err = parseDateTime(opts.untilStr, loc, true)
			if err != nil {
				return sel, fmt.Errorf("--until: %w", err)
			}
		} else {
			sel.until = now
		}
		if sel.hasSince && sel.until.Before(sel.since) {
			return sel, fmt.Errorf("--until (%s) is before --since (%s)",
				sel.until.Format("2006-01-02 15:04"), sel.since.Format("2006-01-02 15:04"))
		}
		switch {
		case hasSince && hasUntil:
			sel.windowDesc = fmt.Sprintf("%s .. %s", sel.since.Format("2006-01-02 15:04"), sel.until.Format("2006-01-02 15:04"))
		case hasSince:
			sel.windowDesc = fmt.Sprintf("since %s", sel.since.Format("2006-01-02 15:04"))
		default:
			sel.windowDesc = fmt.Sprintf("until %s", sel.until.Format("2006-01-02 15:04"))
		}
		sel.maxWeeks = 8
	} else {
		if opts.weeks < 1 {
			return sel, fmt.Errorf("--weeks must be at least 1 (got %d)", opts.weeks)
		}
		sel.since = StartOfWeeksWindow(now, opts.weeks)
		sel.hasSince = true
		sel.until = now
		if opts.weeks == 1 {
			sel.windowDesc = fmt.Sprintf("%s .. %s (current ISO week)",
				sel.since.Format("2006-01-02 15:04"), sel.until.Format("2006-01-02 15:04"))
		} else {
			sel.windowDesc = fmt.Sprintf("%s .. %s (%d ISO weeks)",
				sel.since.Format("2006-01-02 15:04"), sel.until.Format("2006-01-02 15:04"), opts.weeks)
		}
		sel.maxWeeks = 8
		if opts.weeks > sel.maxWeeks {
			sel.maxWeeks = opts.weeks
		}
	}

	sel.targetAuthor = strings.TrimSpace(opts.author)
	return sel, nil
}

func resolveAuthor(repo *GitRepo, sel *selectionFilter) error {
	if sel.targetAuthor == "" {
		sel.targetAuthor = repo.UserEmail()
	}
	if sel.targetAuthor == "" {
		return fmt.Errorf("git config user.email is not set; pass --author <email>")
	}
	sel.authorDesc = sel.targetAuthor
	return nil
}

func loadFilteredCommits(repo *GitRepo, sel selectionFilter) ([]Commit, error) {
	commits, err := repo.LoadCommits(sel.since)
	if err != nil {
		return nil, err
	}
	for i := range commits {
		c := &commits[i]
		inStart := !sel.hasSince || !c.AuthorDate.Before(sel.since)
		inEnd := !c.AuthorDate.After(sel.until)
		c.InRange = inStart && inEnd
		if sel.targetAuthor == "" {
			c.AuthorMatches = true
		} else {
			c.AuthorMatches = strings.EqualFold(strings.TrimSpace(c.AuthorEmail), sel.targetAuthor)
		}
	}
	return commits, nil
}

func runStats(opts cliOptions, sel selectionFilter, cfg ScheduleConfig, loc *time.Location, now time.Time, stdout, stderr io.Writer) int {
	repo, err := OpenGitRepo(opts.repoPath)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}

	_, branchShort, detached, err := repo.CurrentBranch()
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}

	authorFiltered := sel.targetAuthor != ""
	if authorFiltered {
		sel.authorDesc = sel.targetAuthor
	} else {
		sel.authorDesc = "all authors"
	}

	commits, err := loadFilteredCommits(repo, sel)
	if err != nil {
		fmt.Fprintf(stderr, "error: load commits: %v\n", err)
		return 1
	}

	st := ComputeTimelineStats(commits, loc)

	// Check if any commits (for --author, or git config user.email by default) need normalizing.
	var normNotice NormalizeNotice
	normAuthor := sel.targetAuthor
	if normAuthor == "" {
		normAuthor = repo.UserEmail()
	}
	if normAuthor != "" {
		normCommits := make([]Commit, len(commits))
		copy(normCommits, commits)
		for i := range normCommits {
			normCommits[i].AuthorMatches = strings.EqualFold(strings.TrimSpace(normCommits[i].AuthorEmail), normAuthor)
		}
		plan := PlanSchedule(normCommits, cfg)
		if len(plan.Changes) > 0 {
			modHashes := make([]string, len(plan.Changes))
			for i, ch := range plan.Changes {
				modHashes[i] = ch.Commit.Hash
			}
			remoteRefs, _ := repo.RemoteRefsContaining(modHashes)
			hasRemote := len(remoteRefs) > 0
			var reasons []string
			if detached {
				reasons = append(reasons, "detached HEAD")
			}
			if hasRemote {
				reasons = append(reasons, "already on remote")
			}
			normNotice = NormalizeNotice{
				Count:      len(plan.Changes),
				NeedsForce: detached || hasRemote,
				ForceWhy:   strings.Join(reasons, ", "),
			}
		}
	}

	tzLabel, _ := now.Zone()
	useColor := !opts.noColor && isTerminal(stdout) && os.Getenv("NO_COLOR") == ""
	var winStart time.Time
	if sel.hasSince {
		winStart = sel.since
	}

	RenderTimelineStats(stdout, st, RenderOptions{
		RepoRoot:        repo.Root,
		Branch:          branchShort,
		AuthorDesc:      sel.authorDesc,
		AuthorFiltered:  authorFiltered,
		WindowDesc:      sel.windowDesc,
		WindowStart:     winStart,
		WindowEnd:       sel.until,
		TZLabel:         tzLabel,
		UseColor:        useColor,
		TermWidth:       detectTerminalWidth(stdout),
		TopAuthorsLimit: opts.topAuthors,
		NormNotice:      normNotice,
	})
	return 0
}

func runNormalize(opts cliOptions, sel selectionFilter, cfg ScheduleConfig, loc *time.Location, now time.Time, stdin io.Reader, stdout, stderr io.Writer) int {
	repo, err := OpenGitRepo(opts.repoPath)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}

	branchRef, branchShort, detached, err := repo.CurrentBranch()
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}

	if err := resolveAuthor(repo, &sel); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}

	commits, err := loadFilteredCommits(repo, sel)
	if err != nil {
		fmt.Fprintf(stderr, "error: load commits: %v\n", err)
		return 1
	}

	plan := PlanSchedule(commits, cfg)

	tzLabel, _ := now.Zone()
	fmt.Fprintf(stdout, "git-timeline %s\n", displayVersion())
	fmt.Fprintf(stdout, "Repo:   %s (branch: %s)\n", repo.Root, branchShort)
	fmt.Fprintf(stdout, "Range:  %s [%s]\n", sel.windowDesc, tzLabel)
	fmt.Fprintf(stdout, "Author: %s\n", sel.authorDesc)
	fmt.Fprintf(stdout, "Window: Mon-Fri %02d:%02d-%02d:%02d (excluded: %s)\n",
		cfg.WindowStartHour, cfg.WindowStartMin, cfg.WindowEndHour, cfg.WindowEndMin, formatExcludedDateList(cfg.ExcludedDates))

	if len(plan.Changes) == 0 {
		if opts.verbose {
			printVerboseInRange(stdout, commits, loc)
		}
		fmt.Fprintf(stdout, "\nNo commits need timestamp normalization.\n")
		return 0
	}

	modHashes := make([]string, len(plan.Changes))
	for i, ch := range plan.Changes {
		modHashes[i] = ch.Commit.Hash
	}
	remoteRefs, err := repo.RemoteRefsContaining(modHashes)
	if err != nil {
		fmt.Fprintf(stderr, "warning: could not check remote refs: %v\n", err)
	}

	printPlan(stdout, commits, plan, loc, opts.verbose)

	for _, w := range plan.Warnings {
		fmt.Fprintf(stdout, "\nWarning: %s\n", w)
	}

	if len(remoteRefs) > 0 {
		fmt.Fprintf(stdout, "\nWarning: %d planned commit(s) are already reachable from remote ref(s): %s\n",
			len(plan.Changes), strings.Join(remoteRefs, ", "))
		fmt.Fprintf(stdout, "Rewriting them will require a force-push (git push --force-with-lease).\n")
	}

	if opts.dryRun {
		fmt.Fprintf(stdout, "\nDry run complete — no commits were modified. Re-run without --dry-run to apply.\n")
		return 0
	}

	// Safety gates before modifying git refs.
	if err := repo.CheckInProgressOperation(); err != nil {
		fmt.Fprintf(stderr, "\nerror: %v\n", err)
		return 1
	}
	if detached && !opts.force {
		fmt.Fprintf(stderr, "\nerror: HEAD is detached; checkout a branch or pass --force to rewrite detached HEAD\n")
		return 1
	}
	if len(remoteRefs) > 0 && !opts.force {
		fmt.Fprintf(stderr, "\nRefusing to rewrite already-pushed commits without --force.\n")
		return 1
	}

	if !opts.nonInteractive {
		confirmed, eof, err := promptConfirm(stdin, stdout, fmt.Sprintf(
			"\nApply these %d timestamp change(s) to branch %s? [y/N]: ",
			len(plan.Changes), branchShort,
		))
		if err != nil {
			fmt.Fprintf(stderr, "\nerror: reading confirmation: %v\n", err)
			return 1
		}
		if !confirmed {
			if eof {
				fmt.Fprintf(stderr, "\nAborted (no input received; pass --non-interactive or -y to skip confirmation).\n")
			} else {
				fmt.Fprintf(stdout, "Aborted — no commits were modified.\n")
			}
			return 1
		}
	}

	res, err := repo.ApplyPlan(plan, branchRef, branchShort, !opts.noBackup, now)
	if err != nil {
		fmt.Fprintf(stderr, "\nerror: apply failed: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "\nApplied successfully!\n")
	fmt.Fprintf(stdout, "  Branch:    %s (%s -> %s)\n", branchShort, shortHash(res.OldHead), shortHash(res.NewHead))
	fmt.Fprintf(stdout, "  Rewritten: %d commit(s) (%d timestamp(s) updated)\n", res.RewrittenCommits, res.TimestampChanged)
	if res.StrippedSigs > 0 {
		fmt.Fprintf(stdout, "  Note:      stripped invalid cryptographic signature(s) from %d rewritten commit(s)\n", res.StrippedSigs)
	}
	if res.BackupRef != "" {
		fmt.Fprintf(stdout, "  Backup:    %s\n", res.BackupRef)
		fmt.Fprintf(stdout, "  Undo with: git reset --hard %s\n", res.BackupRef)
	}
	return 0
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func printPlan(w io.Writer, commits []Commit, plan SchedulePlan, loc *time.Location, verbose bool) {
	daysChanged := make(map[string]bool)
	for _, ch := range plan.Changes {
		daysChanged[ch.Commit.AuthorDate.In(loc).Format("2006-01-02")] = true
	}

	fmt.Fprintf(w, "\nPlanned changes (%d commit(s) across %d day(s)):\n", len(plan.Changes), len(daysChanged))

	currentDay := ""
	for _, c := range commits {
		ch, changed := plan.ByHash[c.Hash]
		if !changed {
			if !verbose || !c.InRange || !c.AuthorMatches {
				continue
			}
		}

		origLT := c.AuthorDate.In(loc)
		dayHeader := origLT.Format("2006-01-02 (Mon)")
		if dayHeader != currentDay {
			currentDay = dayHeader
			fmt.Fprintf(w, "\n  %s\n", dayHeader)
		}

		subj := truncateSubject(c.Subject, 58)
		if !changed {
			fmt.Fprintf(w, "    %s  %s                         %-17s %s\n",
				shortHash(c.Hash),
				origLT.Format("15:04:05"),
				"[ok]",
				subj,
			)
			continue
		}

		if ch.Reason == ReasonCommitterAlign {
			origComm := c.CommitterDate.In(loc)
			newComm := ch.NewCommitterDate.In(loc)
			fmt.Fprintf(w, "    %s  comm %s -> %s     %-17s %s\n",
				shortHash(c.Hash),
				origComm.Format("01-02 15:04"),
				newComm.Format("01-02 15:04"),
				"["+string(ch.Reason)+"]",
				subj,
			)
			continue
		}

		newLT := ch.NewAuthorDate.In(loc)
		delta := "(" + formatDelta(newLT.Sub(origLT)) + ")"
		fmt.Fprintf(w, "    %s  %s -> %s  %-10s  %-17s %s\n",
			shortHash(c.Hash),
			origLT.Format("15:04:05"),
			newLT.Format("15:04:05"),
			delta,
			"["+string(ch.Reason)+"]",
			subj,
		)
	}
}

func printVerboseInRange(w io.Writer, commits []Commit, loc *time.Location) {
	currentDay := ""
	for _, c := range commits {
		if !c.InRange || !c.AuthorMatches {
			continue
		}
		origLT := c.AuthorDate.In(loc)
		dayHeader := origLT.Format("2006-01-02 (Mon)")
		if dayHeader != currentDay {
			currentDay = dayHeader
			fmt.Fprintf(w, "\n  %s\n", dayHeader)
		}
		fmt.Fprintf(w, "    %s  %s  [ok]  %s\n",
			shortHash(c.Hash),
			origLT.Format("15:04:05"),
			truncateSubject(c.Subject, 64),
		)
	}
}

func parseHHMM(s string) (int, int, error) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("expected HH:MM, got %q", s)
	}
	h, err := strconv.Atoi(parts[0])
	if err != nil || h < 0 || h > 23 {
		return 0, 0, fmt.Errorf("invalid hour in %q", s)
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil || m < 0 || m > 59 {
		return 0, 0, fmt.Errorf("invalid minute in %q", s)
	}
	return h, m, nil
}

func parseDateTime(s string, loc *time.Location, endOfDay bool) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.In(loc), nil
	}
	layouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
	}
	for _, layout := range layouts {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	if t, err := time.ParseInLocation("2006-01-02", s, loc); err == nil {
		if endOfDay {
			return time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 0, loc), nil
		}
		return t, nil
	}
	return time.Time{}, fmt.Errorf("invalid date/time %q (expected YYYY-MM-DD or 'YYYY-MM-DD HH:MM')", s)
}

func formatExcludedDateList(d DateExclusionSet) string {
	var all []string
	for k := range d.Recurring {
		all = append(all, k)
	}
	for k := range d.Exact {
		all = append(all, k)
	}
	sort.Strings(all)
	if len(all) == 0 {
		return "none"
	}
	return strings.Join(all, ", ")
}

func formatDelta(d time.Duration) string {
	sign := "+"
	if d < 0 {
		sign = "-"
		d = -d
	}
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	s := int((d % time.Minute) / time.Second)
	if h > 0 {
		return fmt.Sprintf("%s%dh%02dm", sign, h, m)
	}
	if m > 0 {
		return fmt.Sprintf("%s%dm%02ds", sign, m, s)
	}
	return fmt.Sprintf("%s%ds", sign, s)
}

func truncateSubject(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-3]) + "..."
}

func promptConfirm(stdin io.Reader, stdout io.Writer, prompt string) (confirmed bool, eof bool, err error) {
	fmt.Fprint(stdout, prompt)
	if stdin == nil {
		return false, true, nil
	}
	reader := bufio.NewReader(stdin)
	line, readErr := reader.ReadString('\n')
	if readErr != nil && readErr != io.EOF {
		return false, false, readErr
	}
	trimmed := strings.ToLower(strings.TrimSpace(line))
	if trimmed == "" && readErr == io.EOF {
		return false, true, nil
	}
	return trimmed == "y" || trimmed == "yes", false, nil
}
