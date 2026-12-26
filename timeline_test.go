package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mustTime(t *testing.T, loc *time.Location, s string) time.Time {
	t.Helper()
	parsed, err := time.ParseInLocation("2006-01-02 15:04:05", s, loc)
	if err != nil {
		t.Fatalf("parse time %q: %v", s, err)
	}
	return parsed
}

func makeCommit(hash string, ts time.Time, subject string, eligible bool) Commit {
	return Commit{
		Hash:           hash,
		AuthorName:     "Test User",
		AuthorEmail:    "dev@example.com",
		AuthorDate:     ts,
		CommitterName:  "Test User",
		CommitterEmail: "dev@example.com",
		CommitterDate:  ts,
		Subject:        subject,
		InRange:        eligible,
		AuthorMatches:  eligible,
	}
}

func TestStartOfISOWeek(t *testing.T) {
	loc := time.UTC
	cases := []struct {
		in   string
		want string
	}{
		{"2026-11-30 09:15:00", "2026-11-30 00:00:00"}, // Mon
		{"2026-12-02 18:00:00", "2026-11-30 00:00:00"}, // Wed
		{"2026-12-05 23:59:14", "2026-11-30 00:00:00"}, // Sat
		{"2026-12-06 12:00:00", "2026-11-30 00:00:00"}, // Sun
		{"2026-12-07 00:00:01", "2026-12-07 00:00:00"}, // Next Mon
	}
	for _, tc := range cases {
		got := StartOfISOWeek(mustTime(t, loc, tc.in))
		want := mustTime(t, loc, tc.want)
		if !got.Equal(want) {
			t.Errorf("StartOfISOWeek(%s) = %s, want %s", tc.in, got.Format(time.DateTime), want.Format(time.DateTime))
		}
	}
}

func TestComputeAndRenderTimelineStats(t *testing.T) {
	loc := time.UTC
	c1 := makeCommit("a1", mustTime(t, loc, "2026-11-23 10:15:00"), "week 1 mon", true)
	c1.AuthorName, c1.AuthorEmail = "Alex", "alex@example.com"
	c1.LinesAdded, c1.LinesRemoved = 120, 15

	c2 := makeCommit("a2", mustTime(t, loc, "2026-12-02 21:05:00"), "week 2 wed 1", true)
	c2.AuthorName, c2.AuthorEmail = "Alex", "alex@users.noreply.github.com" // same name via GitHub web UI merges into Alex
	c2.LinesAdded, c2.LinesRemoved = 80, 40

	c3 := makeCommit("a3", mustTime(t, loc, "2026-12-02 21:40:00"), "week 2 wed 2", true)
	c3.AuthorName, c3.AuthorEmail = "Bob", "bob@example.com"
	c3.LinesAdded, c3.LinesRemoved = 45, 10

	c4 := makeCommit("a4", mustTime(t, loc, "2026-12-05 14:00:00"), "week 2 sat", true)
	c4.AuthorName, c4.AuthorEmail = "Cara", "cara@example.com"
	c4.LinesAdded, c4.LinesRemoved = 10, 5

	c5 := makeCommit("a5", mustTime(t, loc, "2026-12-05 15:00:00"), "filtered out", false)
	c5.LinesAdded, c5.LinesRemoved = 999, 999

	commits := []Commit{c1, c2, c3, c4, c5}

	st := ComputeTimelineStats(commits, loc)
	if st.TotalCommits != 4 {
		t.Fatalf("TotalCommits = %d, want 4", st.TotalCommits)
	}
	if st.TotalAdded != 255 || st.TotalRemoved != 70 {
		t.Fatalf("Lines = +%d/-%d, want +255/-70", st.TotalAdded, st.TotalRemoved)
	}
	if st.ActiveDays != 3 {
		t.Fatalf("ActiveDays = %d, want 3", st.ActiveDays)
	}
	if st.PeakHour != 21 || st.PeakHourCnt != 2 {
		t.Fatalf("PeakHour = %d (%d), want 21 (2)", st.PeakHour, st.PeakHourCnt)
	}
	if st.PeakWeekday != 2 || st.PeakWeekCnt != 2 { // Wed = 2
		t.Fatalf("PeakWeekday = %d (%d), want 2 (2)", st.PeakWeekday, st.PeakWeekCnt)
	}
	if len(st.Authors) != 3 || st.Authors[0].Name != "Alex" || st.Authors[0].Commits != 2 {
		t.Fatalf("unexpected Authors ranking: %+v", st.Authors)
	}

	// 1. Plain rendering (TermWidth=0 -> compact <40-col plot fallback, TopAuthorsLimit=2, normal notice).
	var buf bytes.Buffer
	RenderTimelineStats(&buf, st, RenderOptions{
		RepoRoot:        "/tmp/demo-repo",
		Branch:          "main",
		AuthorDesc:      "all authors",
		AuthorFiltered:  false,
		WindowDesc:      "2026-11-23 .. 2026-12-05",
		WindowStart:     mustTime(t, loc, "2026-11-23 00:00:00"),
		WindowEnd:       mustTime(t, loc, "2026-12-05 23:59:59"),
		TZLabel:         "UTC",
		UseColor:        false,
		TermWidth:       0,
		TopAuthorsLimit: 2,
		NormNotice: NormalizeNotice{
			Count:      2,
			NeedsForce: false,
		},
	})
	out := buf.String()
	for _, want := range []string{
		"git-timeline " + displayVersion() + "  demo-repo (main)",
		"Commits: 4 (3 active days, 1.3/day)   Lines: +255 / -70   Peak: Wed 21:00",
		"Activity (+added & -removed | commits)",
		" ├ 2",
		" ┘ 0",
		"Top Committers (top 2 of 3)",
		"Alex",
		"Bob",
		"! 2 commit(s) need normalizing (run with --normalize)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected output to contain %q, got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Cara") {
		t.Errorf("expected 3rd author Cara to be truncated by TopAuthorsLimit=2:\n%s", out)
	}
	// Verify low vertical footprint (<= 22 lines).
	lineCount := len(strings.Split(strings.TrimRight(out, "\n"), "\n"))
	if lineCount > 22 {
		t.Errorf("expected compact vertical footprint <= 22 lines, got %d:\n%s", lineCount, out)
	}

	// 2. Color rendering + AuthorFiltered=true (hides Top Committers) + NeedsForce red notice + narrow TermWidth=44 across 90 days.
	var colorBuf bytes.Buffer
	RenderTimelineStats(&colorBuf, st, RenderOptions{
		RepoRoot:       "/tmp/demo-repo",
		Branch:         "main",
		AuthorDesc:     "alex@example.com",
		AuthorFiltered: true,
		WindowDesc:     "90 days",
		WindowStart:    mustTime(t, loc, "2026-09-10 00:00:00"),
		WindowEnd:      mustTime(t, loc, "2026-12-08 23:59:59"),
		TZLabel:        "UTC",
		UseColor:       true,
		TermWidth:      44,
		NormNotice: NormalizeNotice{
			Count:      3,
			NeedsForce: true,
			ForceWhy:   "already on remote",
		},
	})
	colorOut := colorBuf.String()
	if strings.Contains(colorOut, "Top Committers") {
		t.Errorf("expected Top Committers hidden when AuthorFiltered=true:\n%s", colorOut)
	}
	// Verify green upward bars, red downward bars, and bold-red --force notice.
	for _, wantANSI := range []string{
		"\033[32m", // green
		"\033[31m", // red
		"\033[1;31m! 3 commit(s) need normalizing (--normalize --force required: already on remote)\033[0m",
	} {
		if !strings.Contains(colorOut, wantANSI) {
			t.Errorf("expected ANSI sequence %q in color output:\n%s", wantANSI, colorOut)
		}
	}

	// Verify chart lines respect narrow TermWidth=44 when stripped of ANSI escapes.
	var plainNarrow bytes.Buffer
	RenderTimelineStats(&plainNarrow, st, RenderOptions{
		RepoRoot:       "/tmp/demo-repo",
		Branch:         "main",
		AuthorDesc:     "alex@example.com",
		AuthorFiltered: true,
		WindowDesc:     "90 days",
		WindowStart:    mustTime(t, loc, "2026-09-10 00:00:00"),
		WindowEnd:      mustTime(t, loc, "2026-12-08 23:59:59"),
		TZLabel:        "UTC",
		UseColor:       false,
		TermWidth:      44,
	})
	inChart := false
	for _, ln := range strings.Split(plainNarrow.String(), "\n") {
		if strings.HasPrefix(ln, "Activity ") {
			inChart = true
			continue
		}
		if inChart && strings.TrimSpace(ln) != "" {
			if cols := len([]rune(ln)); cols > 44 {
				t.Errorf("chart line exceeded TermWidth=44 (%d cols): %q", cols, ln)
			}
		}
	}
}

func TestWeekendsAndExcludedDatesSkipped(t *testing.T) {
	loc := time.UTC
	cfg := DefaultScheduleConfig(loc)
	ds, err := ParseExcludedDates([]string{"12-25", "01-01", "2026-12-03"})
	if err != nil {
		t.Fatal(err)
	}
	cfg.ExcludedDates = ds

	commits := []Commit{
		makeCommit("aaa1111", mustTime(t, loc, "2026-12-05 14:00:00"), "Saturday", true),
		makeCommit("bbb2222", mustTime(t, loc, "2026-12-06 10:30:00"), "Sunday", true),
		makeCommit("ccc3333", mustTime(t, loc, "2026-12-25 11:00:00"), "Recurring excluded", true),
		makeCommit("ddd4444", mustTime(t, loc, "2026-01-01 15:00:00"), "Recurring excluded 2", true),
		makeCommit("eee5555", mustTime(t, loc, "2026-12-03 13:00:00"), "Exact excluded", true),
		makeCommit("fff6666", mustTime(t, loc, "2026-12-04 07:59:59"), "Before window", true),
		makeCommit("ggg7777", mustTime(t, loc, "2026-12-04 20:00:00"), "At window end", true),
	}

	plan := PlanSchedule(commits, cfg)
	if len(plan.Changes) != 0 {
		t.Fatalf("expected 0 changes for excluded dates/outside window, got %d: %+v", len(plan.Changes), plan.Changes)
	}
}

func TestSingleWindowCommitPlacement(t *testing.T) {
	loc := time.UTC
	cfg := DefaultScheduleConfig(loc)

	c := makeCommit("1234567890abcdef", mustTime(t, loc, "2026-12-04 14:00:00"), "Midday commit", true)
	plan1 := PlanSchedule([]Commit{c}, cfg)
	plan2 := PlanSchedule([]Commit{c}, cfg)

	if len(plan1.Changes) != 1 {
		t.Fatalf("expected 1 change, got %d", len(plan1.Changes))
	}
	got := plan1.Changes[0].NewAuthorDate
	winEnd := mustTime(t, loc, "2026-12-04 20:00:00")
	dayEnd := mustTime(t, loc, "2026-12-04 23:59:59")
	if !got.After(winEnd) || got.After(dayEnd) {
		t.Fatalf("expected commit strictly inside (20:00, 23:59:59], got %s", got.Format(time.DateTime))
	}
	if !got.Equal(plan2.Changes[0].NewAuthorDate) {
		t.Fatalf("expected deterministic output: %s != %s", got, plan2.Changes[0].NewAuthorDate)
	}
}

func TestShiftsCollidingPostWindowCommitsAndPreservesLateOnes(t *testing.T) {
	loc := time.UTC
	cfg := DefaultScheduleConfig(loc)

	times := []string{
		"2026-12-04 09:57:02",
		"2026-12-04 10:39:41",
		"2026-12-04 10:54:31",
		"2026-12-04 11:24:31",
		"2026-12-04 11:49:54",
		"2026-12-04 11:58:21",
		"2026-12-04 12:08:52",
		"2026-12-04 18:48:06",
		"2026-12-04 18:59:48",
		"2026-12-04 19:14:38",
		"2026-12-04 21:04:49", // post-window commit in the way
		"2026-12-04 21:14:53", // post-window commit in the way
		"2026-12-04 21:27:04", // post-window commit in the way
		"2026-12-04 23:15:42", // late commit: plenty of room before it
	}

	var commits []Commit
	for i, ts := range times {
		commits = append(commits, makeCommit(fmt.Sprintf("hash%02dabcdef", i), mustTime(t, loc, ts), fmt.Sprintf("commit %d", i), true))
	}

	plan := PlanSchedule(commits, cfg)

	winEnd := mustTime(t, loc, "2026-12-04 20:00:00")
	lateOrig := mustTime(t, loc, "2026-12-04 23:15:42")

	if _, changed := plan.ByHash["hash13abcdef"]; changed {
		t.Fatalf("expected 23:15:42 commit to remain untouched, but it was changed")
	}

	for _, idx := range []int{10, 11, 12} {
		h := fmt.Sprintf("hash%02dabcdef", idx)
		ch, ok := plan.ByHash[h]
		if !ok {
			t.Fatalf("expected post-window commit %d to be shifted forward", idx)
		}
		if ch.Reason != ReasonSlotShift {
			t.Errorf("commit %d reason = %s, want %s", idx, ch.Reason, ReasonSlotShift)
		}
		if ch.NewAuthorDate.Before(commits[idx].AuthorDate) {
			t.Errorf("commit %d moved earlier: %s -> %s", idx, commits[idx].AuthorDate, ch.NewAuthorDate)
		}
	}

	var prev time.Time
	for i, c := range commits {
		cur := c.AuthorDate
		if ch, ok := plan.ByHash[c.Hash]; ok {
			cur = ch.NewAuthorDate
		}
		if cur.Before(winEnd) {
			t.Errorf("commit %d landed before 20:00: %s", i, cur)
		}
		if i > 0 && !cur.After(prev) {
			t.Errorf("commit %d (%s) is not strictly after commit %d (%s)", i, cur, i-1, prev)
		}
		if i < 13 && !cur.Before(lateOrig) {
			t.Errorf("commit %d (%s) collided with untouched 23:15 commit", i, cur)
		}
		prev = cur
	}
}

func TestShortPostWindowCollision(t *testing.T) {
	loc := time.UTC
	cfg := DefaultScheduleConfig(loc)

	commits := []Commit{
		makeCommit("c1", mustTime(t, loc, "2026-12-02 10:00:00"), "commit 1", true),
		makeCommit("c2", mustTime(t, loc, "2026-12-02 14:30:00"), "commit 2", true),
		makeCommit("c3", mustTime(t, loc, "2026-12-02 17:45:00"), "commit 3", true),
		makeCommit("c4", mustTime(t, loc, "2026-12-02 20:15:00"), "20:15 blocker", true),
	}

	plan := PlanSchedule(commits, cfg)
	if len(plan.Changes) != 4 {
		t.Fatalf("expected all 4 commits to be scheduled, got %d", len(plan.Changes))
	}

	c4 := plan.ByHash["c4"]
	if !c4.NewAuthorDate.After(mustTime(t, loc, "2026-12-02 20:30:00")) {
		t.Errorf("expected 20:15 blocker to be pushed noticeably forward, got %s", c4.NewAuthorDate.Format("15:04:05"))
	}
	for i := 1; i < len(plan.Changes); i++ {
		gap := plan.Changes[i].NewAuthorDate.Sub(plan.Changes[i-1].NewAuthorDate)
		if gap < 5*time.Minute {
			t.Errorf("gap between commit %d and %d too tight: %v", i-1, i, gap)
		}
	}
}

func TestExtremeCrowdingStaysStrictlyWithinSameDay(t *testing.T) {
	loc := time.UTC
	cfg := DefaultScheduleConfig(loc)

	var commits []Commit
	base := mustTime(t, loc, "2026-12-01 09:00:00")
	for i := 0; i < 60; i++ {
		commits = append(commits, makeCommit(fmt.Sprintf("win-%03d", i), base.Add(time.Duration(i)*10*time.Minute), "win", true))
	}
	late := mustTime(t, loc, "2026-12-01 23:50:00")
	for i := 0; i < 5; i++ {
		commits = append(commits, makeCommit(fmt.Sprintf("post-%03d", i), late.Add(time.Duration(i)*time.Minute), "post", true))
	}

	plan := PlanSchedule(commits, cfg)
	winEnd := mustTime(t, loc, "2026-12-01 20:00:00")
	dayEnd := mustTime(t, loc, "2026-12-01 23:59:59")

	var prev time.Time
	for i, c := range commits {
		cur := c.AuthorDate
		if ch, ok := plan.ByHash[c.Hash]; ok {
			cur = ch.NewAuthorDate
		}
		if cur.Before(winEnd) || cur.After(dayEnd) {
			t.Fatalf("commit %d (%s) outside [20:00:00, 23:59:59]", i, cur.Format(time.DateTime))
		}
		if i > 0 && !cur.After(prev) {
			t.Fatalf("commit %d (%s) not strictly after %d (%s)", i, cur, i-1, prev)
		}
		prev = cur
	}
}

func TestFixedAuthorBarrierRespected(t *testing.T) {
	loc := time.UTC
	cfg := DefaultScheduleConfig(loc)

	commits := []Commit{
		makeCommit("mine1", mustTime(t, loc, "2026-12-02 10:00:00"), "mine 1", true),
		makeCommit("mine2", mustTime(t, loc, "2026-12-02 15:00:00"), "mine 2", true),
		{
			Hash:          "other1",
			AuthorEmail:   "teammate@example.com",
			AuthorDate:    mustTime(t, loc, "2026-12-02 20:20:00"),
			CommitterDate: mustTime(t, loc, "2026-12-02 20:20:00"),
			Subject:       "other author commit",
			InRange:       true,
			AuthorMatches: false,
		},
	}

	plan := PlanSchedule(commits, cfg)
	if _, moved := plan.ByHash["other1"]; moved {
		t.Fatalf("non-matching author commit must not be modified")
	}
	m1 := plan.ByHash["mine1"].NewAuthorDate
	m2 := plan.ByHash["mine2"].NewAuthorDate
	barrier := mustTime(t, loc, "2026-12-02 20:20:00")
	if !m1.Before(m2) || !m2.Before(barrier) {
		t.Fatalf("expected mine1 (%s) < mine2 (%s) < barrier (%s)", m1, m2, barrier)
	}
}

func TestCommitterDateOnlyViolationSameDayAndLaterDay(t *testing.T) {
	loc := time.UTC
	cfg := DefaultScheduleConfig(loc)

	// Case 1: Same-day daytime amend of an early-morning commit -> aligns to AuthorDate on same day.
	sameDay := Commit{
		Hash:          "amended-sameday",
		AuthorEmail:   "dev@example.com",
		AuthorDate:    mustTime(t, loc, "2026-12-04 07:15:00"),
		CommitterDate: mustTime(t, loc, "2026-12-04 13:45:00"),
		Subject:       "same-day amended commit",
		InRange:       true,
		AuthorMatches: true,
	}
	plan1 := PlanSchedule([]Commit{sameDay}, cfg)
	assertDateInvariants(t, []Commit{sameDay}, plan1, cfg)
	if len(plan1.Changes) != 1 {
		t.Fatalf("expected 1 committer-align change, got %d", len(plan1.Changes))
	}
	if plan1.Changes[0].Reason != ReasonCommitterAlign {
		t.Fatalf("reason = %s, want %s", plan1.Changes[0].Reason, ReasonCommitterAlign)
	}
	if !plan1.Changes[0].NewCommitterDate.Equal(sameDay.AuthorDate) {
		t.Fatalf("expected same-day committer aligned to %s, got %s", sameDay.AuthorDate, plan1.Changes[0].NewCommitterDate)
	}

	// Case 2: Later-day daytime rebase -> CommitterDate normalized on its own date (2026-12-04), AuthorDate kept on 2026-12-03.
	laterDay := Commit{
		Hash:          "amended-laterday",
		AuthorEmail:   "dev@example.com",
		AuthorDate:    mustTime(t, loc, "2026-12-03 22:10:00"),
		CommitterDate: mustTime(t, loc, "2026-12-04 13:45:00"),
		Subject:       "later-day rebased commit",
		InRange:       true,
		AuthorMatches: true,
	}
	plan2 := PlanSchedule([]Commit{laterDay}, cfg)
	assertDateInvariants(t, []Commit{laterDay}, plan2, cfg)
	if len(plan2.Changes) != 1 {
		t.Fatalf("expected 1 committer-align change, got %d", len(plan2.Changes))
	}
	ch2 := plan2.Changes[0]
	if ch2.Reason != ReasonCommitterAlign {
		t.Fatalf("reason = %s, want %s", ch2.Reason, ReasonCommitterAlign)
	}
	if !ch2.NewAuthorDate.Equal(laterDay.AuthorDate) {
		t.Fatalf("expected AuthorDate unchanged (%s), got %s", laterDay.AuthorDate, ch2.NewAuthorDate)
	}
	if ch2.NewCommitterDate.In(loc).Format("2006-01-02") != "2026-12-04" {
		t.Fatalf("expected CommitterDate normalized on 2026-12-04, got %s", ch2.NewCommitterDate)
	}
	if !ch2.NewCommitterDate.After(mustTime(t, loc, "2026-12-04 20:00:00")) {
		t.Fatalf("expected CommitterDate after 20:00 on 2026-12-04, got %s", ch2.NewCommitterDate)
	}
}

func TestRewriteRawCommitStripsSignatureAndPreservesBody(t *testing.T) {
	raw := []byte("tree 1111111111111111111111111111111111111111\n" +
		"parent 2222222222222222222222222222222222222222\n" +
		"parent 3333333333333333333333333333333333333333\n" +
		"author Jane Doe <jane@example.com> 1700000000 +0000\n" +
		"committer Jane Doe <jane@example.com> 1700000000 +0000\n" +
		"gpgsig -----BEGIN PGP SIGNATURE-----\n" +
		" \n" +
		" iQEzBAABCAAdFiEEtest\n" +
		" -----END PGP SIGNATURE-----\n" +
		"encoding UTF-8\n" +
		"\n" +
		"Subject line\n\nBody with unicode — 日本語\n")

	loc := time.FixedZone("CET", 3600)
	newTS := time.Date(2026, 12, 4, 21, 15, 30, 0, loc)
	oldToNew := map[string]string{
		"2222222222222222222222222222222222222222": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}

	got, stripped, err := rewriteRawCommit(raw, oldToNew, &newTS, &newTS)
	if err != nil {
		t.Fatal(err)
	}
	if !stripped {
		t.Fatalf("expected gpgsig to be stripped")
	}
	s := string(got)
	if strings.Contains(s, "gpgsig") || strings.Contains(s, "PGP SIGNATURE") {
		t.Fatalf("gpgsig still present in rewritten commit:\n%s", s)
	}
	if !strings.Contains(s, "parent aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\nparent 3333333333333333333333333333333333333333\n") {
		t.Fatalf("parents not remapped cleanly:\n%s", s)
	}
	wantIdent := fmt.Sprintf("author Jane Doe <jane@example.com> %d +0100\n", newTS.Unix())
	if !strings.Contains(s, wantIdent) {
		t.Fatalf("missing expected author line %q in:\n%s", wantIdent, s)
	}
	if !strings.HasSuffix(s, "encoding UTF-8\n\nSubject line\n\nBody with unicode — 日本語\n") {
		t.Fatalf("body/encoding not preserved:\n%s", s)
	}
}

func runGitCmd(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func commitFile(t *testing.T, dir, filename, content, msg, authorName, authorEmail, dateStr string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, dir, nil, "add", filename)
	env := []string{
		"GIT_AUTHOR_NAME=" + authorName,
		"GIT_AUTHOR_EMAIL=" + authorEmail,
		"GIT_COMMITTER_NAME=" + authorName,
		"GIT_COMMITTER_EMAIL=" + authorEmail,
		"GIT_AUTHOR_DATE=" + dateStr,
		"GIT_COMMITTER_DATE=" + dateStr,
	}
	runGitCmd(t, dir, env, "commit", "-m", msg)
	return runGitCmd(t, dir, nil, "rev-parse", "HEAD")
}

func TestEndToEndStatsAndNormalizeWorkflow(t *testing.T) {
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "work")
	bareDir := filepath.Join(tmp, "remote.git")

	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, tmp, nil, "init", "--bare", bareDir)
	runGitCmd(t, repoDir, nil, "init", "-b", "main")
	runGitCmd(t, repoDir, nil, "config", "user.name", "Alex")
	runGitCmd(t, repoDir, nil, "config", "user.email", "alex@example.com")
	runGitCmd(t, repoDir, nil, "remote", "add", "origin", bareDir)

	// 1. Commit from 5 weeks ago (outside default --weeks 4 window, pushed to origin).
	cOldPushed := commitFile(t, repoDir, "a.txt", "v1\n", "five weeks ago commit", "Alex", "alex@example.com", "2026-10-30 11:00:00 +0000")
	runGitCmd(t, repoDir, nil, "push", "-u", "origin", "main")

	// 2. Current week commits (unpushed, within default --weeks 4 window).
	commitFile(t, repoDir, "b.txt", "v1\n", "wed commit 1", "Alex", "alex@example.com", "2026-12-02 10:15:00 +0000")
	commitFile(t, repoDir, "b.txt", "v2\n", "wed commit 2", "Alex", "alex@example.com", "2026-12-02 16:40:00 +0000")
	commitFile(t, repoDir, "b.txt", "v3\n", "wed 20:10 commit", "Alex", "alex@example.com", "2026-12-02 20:10:00 +0000")
	commitFile(t, repoDir, "c.txt", "team\n", "other author thu", "Bob", "bob@example.com", "2026-12-03 14:00:00 +0000")
	origHead := commitFile(t, repoDir, "d.txt", "sat\n", "sat commit", "Alex", "alex@example.com", "2026-12-05 13:00:00 +0000")
	origTree := runGitCmd(t, repoDir, nil, "rev-parse", "HEAD^{tree}")

	fixedNow := func() time.Time {
		return time.Date(2026, 12, 5, 23, 30, 0, 0, time.UTC)
	}

	// Default invocation (--weeks 4, all authors in stats; normalization notice checks git user.email = alex@example.com)
	// prints combined activity chart + Top Committers + normalization notice without modifying HEAD.
	var statsOut, statsErr bytes.Buffer
	code := runCLI([]string{"--repo", repoDir, "--tz", "UTC"}, strings.NewReader(""), &statsOut, &statsErr, fixedNow)
	if code != 0 {
		t.Fatalf("default stats run failed (code %d): %s\n%s", code, statsOut.String(), statsErr.String())
	}
	for _, want := range []string{
		"git-timeline " + displayVersion(),
		"Commits: 5 (",
		"Activity (+added & -removed | commits)",
		"Top Committers",
		"Alex",
		"Bob",
		"! 3 commit(s) need normalizing (run with --normalize)",
	} {
		if !strings.Contains(statsOut.String(), want) {
			t.Fatalf("expected %q in default stats output:\n%s", want, statsOut.String())
		}
	}
	if gotHead := runGitCmd(t, repoDir, nil, "rev-parse", "HEAD"); gotHead != origHead {
		t.Fatalf("default stats run modified HEAD")
	}

	// --version flag prints version.
	var verOut, verErr bytes.Buffer
	if code := runCLI([]string{"--version"}, strings.NewReader(""), &verOut, &verErr, fixedNow); code != 0 {
		t.Fatalf("--version failed: %s", verErr.String())
	}
	if !strings.HasPrefix(verOut.String(), "git-timeline v0.2.") {
		t.Fatalf("unexpected --version output: %q", verOut.String())
	}

	// --dry-run without --normalize returns exit code 2.
	var badOut, badErr bytes.Buffer
	if code := runCLI([]string{"--repo", repoDir, "--dry-run"}, strings.NewReader(""), &badOut, &badErr, fixedNow); code != 2 {
		t.Fatalf("expected exit 2 for --dry-run without --normalize, got %d", code)
	}

	// Normalize dry-run (default: --weeks 4, git config user.email -> 3 Alex commits on Wed; Bob's Thu commit untouched) must not modify HEAD.
	var dryOut, dryErr bytes.Buffer
	code = runCLI([]string{"--repo", repoDir, "--tz", "UTC", "--normalize", "--dry-run"}, strings.NewReader(""), &dryOut, &dryErr, fixedNow)
	if code != 0 {
		t.Fatalf("normalize dry-run failed (code %d): %s\n%s", code, dryOut.String(), dryErr.String())
	}
	if gotHead := runGitCmd(t, repoDir, nil, "rev-parse", "HEAD"); gotHead != origHead {
		t.Fatalf("dry-run modified HEAD: %s -> %s", origHead, gotHead)
	}
	if !strings.Contains(dryOut.String(), "git-timeline "+displayVersion()) {
		t.Fatalf("expected version header in normalize output:\n%s", dryOut.String())
	}
	if !strings.Contains(dryOut.String(), "Planned changes (3 commit(s) across 1 day(s))") {
		t.Fatalf("unexpected dry-run output:\n%s", dryOut.String())
	}

	// Filtering explicitly by --author bob@example.com hides Top Committers and targets Bob in both stats and normalize.
	var authStatsOut, authStatsErr bytes.Buffer
	if code := runCLI([]string{"--repo", repoDir, "--tz", "UTC", "--author", "bob@example.com"}, strings.NewReader(""), &authStatsOut, &authStatsErr, fixedNow); code != 0 {
		t.Fatalf("author stats failed: %s", authStatsErr.String())
	}
	if !strings.Contains(authStatsOut.String(), "Commits: 1 (") {
		t.Fatalf("expected 1 Bob commit in 4-week stats:\n%s", authStatsOut.String())
	}
	if strings.Contains(authStatsOut.String(), "Top Committers") {
		t.Fatalf("expected Top Committers hidden when --author is set:\n%s", authStatsOut.String())
	}
	if !strings.Contains(authStatsOut.String(), "! 1 commit(s) need normalizing (run with --normalize)") {
		t.Fatalf("expected 1 Bob normalization notice:\n%s", authStatsOut.String())
	}
	var authNormOut, authNormErr bytes.Buffer
	if code := runCLI([]string{"--repo", repoDir, "--tz", "UTC", "--normalize", "--dry-run", "--author", "bob@example.com"}, strings.NewReader(""), &authNormOut, &authNormErr, fixedNow); code != 0 {
		t.Fatalf("author normalize dry-run failed: %s", authNormErr.String())
	}
	if !strings.Contains(authNormOut.String(), "Planned changes (1 commit(s) across 1 day(s))") {
		t.Fatalf("expected 1 Bob planned change:\n%s", authNormOut.String())
	}

	// Interactive prompt: EOF aborts and hints --non-interactive.
	var eofOut, eofErr bytes.Buffer
	code = runCLI([]string{"--repo", repoDir, "--tz", "UTC", "--normalize"}, strings.NewReader(""), &eofOut, &eofErr, fixedNow)
	if code == 0 {
		t.Fatalf("expected EOF on confirmation prompt to abort, got code 0")
	}
	if !strings.Contains(eofErr.String(), "--non-interactive") {
		t.Fatalf("expected --non-interactive hint on EOF, got: %s", eofErr.String())
	}

	// Interactive prompt: declining with "n" or Enter aborts.
	for _, resp := range []string{"n\n", "\n"} {
		var noOut, noErr bytes.Buffer
		code = runCLI([]string{"--repo", repoDir, "--tz", "UTC", "--normalize"}, strings.NewReader(resp), &noOut, &noErr, fixedNow)
		if code == 0 {
			t.Fatalf("expected response %q to abort, got code 0", resp)
		}
		if !strings.Contains(noOut.String(), "Aborted") {
			t.Fatalf("expected Aborted message for response %q, got:\n%s", resp, noOut.String())
		}
	}

	// Interactive prompt: confirming with "y" applies changes.
	var applyOut, applyErr bytes.Buffer
	code = runCLI([]string{"--repo", repoDir, "--tz", "UTC", "--normalize"}, strings.NewReader("y\n"), &applyOut, &applyErr, fixedNow)
	if code != 0 {
		t.Fatalf("interactive apply failed (code %d): %s\n%s", code, applyOut.String(), applyErr.String())
	}
	newHead := runGitCmd(t, repoDir, nil, "rev-parse", "HEAD")
	if newHead == origHead {
		t.Fatalf("expected HEAD to change after apply")
	}
	if newTree := runGitCmd(t, repoDir, nil, "rev-parse", "HEAD^{tree}"); newTree != origTree {
		t.Fatalf("HEAD tree changed! %s != %s", newTree, origTree)
	}

	// 5-weeks-ago commit hash must remain untouched.
	anc := runGitCmd(t, repoDir, nil, "merge-base", cOldPushed, newHead)
	if anc != cOldPushed {
		t.Fatalf("commit outside 4-week window was rewritten unexpectedly")
	}

	// Re-running stats and --normalize --dry-run now reports 0 changes needed.
	var postStatsOut, postStatsErr bytes.Buffer
	if code := runCLI([]string{"--repo", repoDir, "--tz", "UTC"}, strings.NewReader(""), &postStatsOut, &postStatsErr, fixedNow); code != 0 {
		t.Fatalf("post-apply stats failed: %s", postStatsErr.String())
	}
	if strings.Contains(postStatsOut.String(), "need normalizing") {
		t.Fatalf("expected no normalization notice after apply, got:\n%s", postStatsOut.String())
	}

	var verifyOut, verifyErr bytes.Buffer
	code = runCLI([]string{"--repo", repoDir, "--tz", "UTC", "--normalize", "--dry-run"}, strings.NewReader(""), &verifyOut, &verifyErr, fixedNow)
	if code != 0 {
		t.Fatalf("verify dry-run failed: %s", verifyErr.String())
	}
	if !strings.Contains(verifyOut.String(), "No commits need timestamp normalization.") {
		t.Fatalf("expected 0 changes after apply, got:\n%s", verifyOut.String())
	}

	// Backup ref uses refs/original/timeline/ and restores exact original HEAD.
	var backupRef string
	for _, line := range strings.Split(applyOut.String(), "\n") {
		if strings.Contains(line, "Backup:") {
			backupRef = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "Backup:"))
		}
	}
	if !strings.HasPrefix(backupRef, "refs/original/timeline/") {
		t.Fatalf("expected refs/original/timeline/ backup ref, got %q", backupRef)
	}
	if gotBackup := runGitCmd(t, repoDir, nil, "rev-parse", backupRef); gotBackup != origHead {
		t.Fatalf("backup ref %s points to %s, want %s", backupRef, gotBackup, origHead)
	}

	// Restore original HEAD, push to origin, and verify stats notice specifies --force is required!
	runGitCmd(t, repoDir, nil, "reset", "--hard", backupRef)
	runGitCmd(t, repoDir, nil, "push", "origin", "main")

	var pushedStatsOut, pushedStatsErr bytes.Buffer
	if code := runCLI([]string{"--repo", repoDir, "--tz", "UTC"}, strings.NewReader(""), &pushedStatsOut, &pushedStatsErr, fixedNow); code != 0 {
		t.Fatalf("pushed stats failed: %s", pushedStatsErr.String())
	}
	if !strings.Contains(pushedStatsOut.String(), "! 3 commit(s) need normalizing (--normalize --force required: already on remote)") {
		t.Fatalf("expected --force notice when commits are already pushed, got:\n%s", pushedStatsOut.String())
	}

	var guardOut, guardErr bytes.Buffer
	code = runCLI([]string{"--repo", repoDir, "--tz", "UTC", "--normalize", "--non-interactive"}, strings.NewReader(""), &guardOut, &guardErr, fixedNow)
	if code == 0 {
		t.Fatalf("expected push-guard to refuse rewriting pushed commits without --force:\n%s", guardOut.String())
	}
	if !strings.Contains(guardErr.String(), "--force") {
		t.Fatalf("expected --force hint in stderr, got: %s", guardErr.String())
	}

	// With --force and --non-interactive it succeeds.
	var forceOut, forceErr bytes.Buffer
	code = runCLI([]string{"--repo", repoDir, "--tz", "UTC", "--normalize", "--force", "--non-interactive"}, strings.NewReader(""), &forceOut, &forceErr, fixedNow)
	if code != 0 {
		t.Fatalf("expected --force --non-interactive apply to succeed, got code %d:\n%s\n%s", code, forceOut.String(), forceErr.String())
	}
}

// assertDateInvariants verifies all core date-correctness invariants on a schedule plan
// and verifies idempotency when PlanSchedule is run a second time on the applied commits.
func assertDateInvariants(t *testing.T, commits []Commit, plan SchedulePlan, cfg ScheduleConfig) {
	t.Helper()
	loc := cfg.Location
	if loc == nil {
		loc = time.Local
	}

	// 1. Check each planned change individually.
	for _, ch := range plan.Changes {
		c := ch.Commit
		if !c.InRange || !c.AuthorMatches {
			t.Fatalf("ineligible commit %s was modified (InRange=%v, AuthorMatches=%v)", c.Hash, c.InRange, c.AuthorMatches)
		}
		if cfg.IsInWindow(ch.NewAuthorDate) {
			t.Fatalf("commit %s NewAuthorDate %s still falls inside quiet window", c.Hash, ch.NewAuthorDate)
		}
		if cfg.IsInWindow(ch.NewCommitterDate) {
			t.Fatalf("commit %s NewCommitterDate %s still falls inside quiet window", c.Hash, ch.NewCommitterDate)
		}
		if ch.Reason == ReasonCommitterAlign {
			if !ch.NewAuthorDate.Equal(c.AuthorDate) {
				t.Fatalf("committer-align commit %s modified AuthorDate: %s -> %s", c.Hash, c.AuthorDate, ch.NewAuthorDate)
			}
		} else {
			origDay := c.AuthorDate.In(loc).Format("2006-01-02")
			newDay := ch.NewAuthorDate.In(loc).Format("2006-01-02")
			if origDay != newDay {
				t.Fatalf("commit %s changed local calendar date: %s -> %s", c.Hash, origDay, newDay)
			}
			if ch.NewAuthorDate.Location() != loc {
				t.Fatalf("commit %s NewAuthorDate location = %v, want %v", c.Hash, ch.NewAuthorDate.Location(), loc)
			}
		}
		if ch.NewCommitterDate.Location() != loc {
			t.Fatalf("commit %s NewCommitterDate location = %v, want %v", c.Hash, ch.NewCommitterDate.Location(), loc)
		}
		_, _, winEnd, _ := cfg.dayBounds(c.AuthorDate.In(loc))
		if ch.Reason == ReasonSlotShift && !c.AuthorDate.In(loc).Before(winEnd) && ch.NewAuthorDate.Before(c.AuthorDate) {
			t.Fatalf("post-window slot-shift commit %s moved earlier: %s -> %s", c.Hash, c.AuthorDate, ch.NewAuthorDate)
		}
		if !cfg.Now.IsZero() {
			nowSec := cfg.Now.In(loc).Truncate(time.Second)
			if ch.Reason != ReasonCommitterAlign && ch.NewAuthorDate.After(nowSec) {
				t.Fatalf("commit %s NewAuthorDate (%s) placed in the future after Now (%s)", c.Hash, ch.NewAuthorDate, nowSec)
			}
			if ch.NewCommitterDate.After(nowSec) {
				t.Fatalf("commit %s NewCommitterDate (%s) placed in the future after Now (%s)", c.Hash, ch.NewCommitterDate, nowSec)
			}
		}
	}

	// 2. Build post-apply commit slice and verify parent -> child CommitterDate monotonicity.
	applied := make([]Commit, len(commits))
	effComm := make(map[string]time.Time, len(commits))
	subMod := make(map[string]bool, len(commits))
	for i, c := range commits {
		ac := c
		mod := false
		if ch, ok := plan.ByHash[c.Hash]; ok {
			if ch.Reason != ReasonCommitterAlign {
				ac.AuthorDate = ch.NewAuthorDate
			}
			ac.CommitterDate = ch.NewCommitterDate
			mod = true
		}
		for _, p := range c.Parents {
			if subMod[p] {
				mod = true
			}
			if pc, ok := effComm[p]; ok && mod && len(plan.Warnings) == 0 {
				if ac.CommitterDate.Before(pc) {
					t.Fatalf("commit %s CommitterDate (%s) < parent %s CommitterDate (%s)",
						c.Hash, ac.CommitterDate.In(loc), p, pc.In(loc))
				}
			}
		}
		applied[i] = ac
		effComm[c.Hash] = ac.CommitterDate
		subMod[c.Hash] = mod
	}

	// 3. Idempotency: re-running PlanSchedule on applied commits must yield 0 changes.
	plan2 := PlanSchedule(applied, cfg)
	if len(plan2.Changes) != 0 {
		t.Fatalf("expected PlanSchedule to be idempotent (0 changes on second run), got %d: %+v",
			len(plan2.Changes), plan2.Changes)
	}
}

func TestParentToChildCommitterMonotonicityLinearAndMerge(t *testing.T) {
	loc := time.UTC
	cfg := DefaultScheduleConfig(loc)

	// Topological graph:
	//   p1 (Wed 11:00 -> shifts to Wed 20:xx+)
	//    ├── c1 (cherry-picked from Tue 22:00, committed Wed 11:05 in-window)
	//    │    └── c2 (cherry-picked from Tue 23:00, committed Wed 20:01 originally outside window!)
	//    └── side (Thu 10:00 -> shifts to Thu 20:xx+)
	//   merge (parents: c2, side; AuthorDate = Wed 23:30, CommitterDate = Thu 10:15 in-window)
	commits := []Commit{
		{
			Hash: "p1", AuthorEmail: "dev@example.com",
			AuthorDate: mustTime(t, loc, "2026-12-02 11:00:00"), CommitterDate: mustTime(t, loc, "2026-12-02 11:00:00"),
			Subject: "base wed daytime", InRange: true, AuthorMatches: true,
		},
		{
			Hash: "c1", Parents: []string{"p1"}, AuthorEmail: "dev@example.com",
			AuthorDate: mustTime(t, loc, "2026-12-01 22:00:00"), CommitterDate: mustTime(t, loc, "2026-12-02 11:05:00"),
			Subject: "cherry-pick 1", InRange: true, AuthorMatches: true,
		},
		{
			Hash: "c2", Parents: []string{"c1"}, AuthorEmail: "dev@example.com",
			AuthorDate: mustTime(t, loc, "2026-12-01 23:00:00"), CommitterDate: mustTime(t, loc, "2026-12-02 20:01:00"),
			Subject: "cherry-pick 2 originally 20:01", InRange: true, AuthorMatches: true,
		},
		{
			Hash: "side", Parents: []string{"p1"}, AuthorEmail: "dev@example.com",
			AuthorDate: mustTime(t, loc, "2026-12-03 10:00:00"), CommitterDate: mustTime(t, loc, "2026-12-03 10:00:00"),
			Subject: "side branch thu daytime", InRange: true, AuthorMatches: true,
		},
		{
			Hash: "merge1", Parents: []string{"c2", "side"}, AuthorEmail: "dev@example.com",
			AuthorDate: mustTime(t, loc, "2026-12-02 23:30:00"), CommitterDate: mustTime(t, loc, "2026-12-03 10:15:00"),
			Subject: "merge commit", InRange: true, AuthorMatches: true,
		},
	}

	plan := PlanSchedule(commits, cfg)
	assertDateInvariants(t, commits, plan, cfg)

	// Explicitly verify c1 & c2 kept their Tuesday AuthorDate while bumping CommitterDate >= p1.
	p1Comm := plan.ByHash["p1"].NewCommitterDate
	c1Ch, ok := plan.ByHash["c1"]
	if !ok {
		t.Fatalf("expected c1 to be in plan")
	}
	if !c1Ch.NewAuthorDate.Equal(commits[1].AuthorDate) {
		t.Fatalf("c1 AuthorDate changed: %s -> %s", commits[1].AuthorDate, c1Ch.NewAuthorDate)
	}
	if c1Ch.NewCommitterDate.Before(p1Comm) {
		t.Fatalf("c1 CommitterDate (%s) < p1 (%s)", c1Ch.NewCommitterDate, p1Comm)
	}

	c2Ch, ok := plan.ByHash["c2"]
	if !ok {
		t.Fatalf("expected c2 CommitterDate (20:01) to be bumped after c1 (%s)", c1Ch.NewCommitterDate)
	}
	if c2Ch.NewCommitterDate.Before(c1Ch.NewCommitterDate) {
		t.Fatalf("c2 CommitterDate (%s) < c1 (%s)", c2Ch.NewCommitterDate, c1Ch.NewCommitterDate)
	}

	sideComm := plan.ByHash["side"].NewCommitterDate
	mergeComm := plan.ByHash["merge1"].NewCommitterDate
	if mergeComm.Before(c2Ch.NewCommitterDate) || mergeComm.Before(sideComm) {
		t.Fatalf("merge CommitterDate (%s) < parents (%s, %s)", mergeComm, c2Ch.NewCommitterDate, sideComm)
	}
}

func TestImmovableDescendantCapsAncestorShift(t *testing.T) {
	loc := time.UTC
	cfg := DefaultScheduleConfig(loc)

	// Teammate cherry-picked a Tue commit on top of our Wed 11:00 commit at Wed 20:25.
	// Even though teammate's AuthorDate is Tue 21:00 (different day group!), its CommitterDate
	// is Wed 20:25 and must cap our Wed 11:00 commit so we don't push past Wed 20:25.
	commits := []Commit{
		{
			Hash: "mine-wed", AuthorEmail: "dev@example.com",
			AuthorDate: mustTime(t, loc, "2026-12-02 11:00:00"), CommitterDate: mustTime(t, loc, "2026-12-02 11:00:00"),
			Subject: "our wed commit", InRange: true, AuthorMatches: true,
		},
		{
			Hash: "bob-child", Parents: []string{"mine-wed"}, AuthorEmail: "bob@example.com",
			AuthorDate: mustTime(t, loc, "2026-12-01 21:00:00"), CommitterDate: mustTime(t, loc, "2026-12-02 20:25:00"),
			Subject: "bob cherry-pick on wed evening", InRange: true, AuthorMatches: false,
		},
	}

	plan := PlanSchedule(commits, cfg)
	assertDateInvariants(t, commits, plan, cfg)

	if _, touched := plan.ByHash["bob-child"]; touched {
		t.Fatalf("bob-child must never be modified")
	}
	mineNew := plan.ByHash["mine-wed"].NewCommitterDate
	bobComm := commits[1].CommitterDate
	if !mineNew.Before(bobComm) {
		t.Fatalf("expected mine-wed (%s) < bob-child CommitterDate (%s)", mineNew, bobComm)
	}
}

func TestCalendarDatePreservationAcrossTimezonesAndDST(t *testing.T) {
	nyLoc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load America/New_York: %v", err)
	}
	cfg := DefaultScheduleConfig(nyLoc)

	tokyo := time.FixedZone("JST", 9*3600)
	pst := time.FixedZone("PST", -8*3600)

	commits := []Commit{
		// Monday after US DST spring-forward (2026-03-09, EDT -0400)
		makeCommit("dst-spring-1", mustTime(t, nyLoc, "2026-03-09 09:30:00"), "spring forward morning", true),
		makeCommit("dst-spring-2", mustTime(t, nyLoc, "2026-03-09 17:45:00"), "spring forward afternoon", true),
		// Monday after US DST fall-back (2026-11-02, EST -0500)
		makeCommit("dst-fall-1", mustTime(t, nyLoc, "2026-11-02 10:15:00"), "fall back morning", true),
		// Commit authored in JST (+0900) whose NY local time is Wed 2026-12-02 11:00 EST (2026-12-03 01:00 JST!)
		makeCommit("cross-tz-jst", time.Date(2026, 12, 3, 1, 0, 0, 0, tokyo), "authored in JST", true),
		// Commit authored in PST (-0800) whose NY local time is Thu 2026-12-03 19:30 EST (16:30 PST)
		makeCommit("cross-tz-pst", time.Date(2026, 12, 3, 16, 30, 0, 0, pst), "authored in PST", true),
	}

	plan := PlanSchedule(commits, cfg)
	if len(plan.Changes) != 5 {
		t.Fatalf("expected all 5 commits to be normalized in NY timezone, got %d", len(plan.Changes))
	}
	assertDateInvariants(t, commits, plan, cfg)
}

func TestTimezoneOffsetsAndDryRunExactMatchEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "tzrepo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repoDir, nil, "init", "-b", "main")
	runGitCmd(t, repoDir, nil, "config", "user.name", "Alex")
	runGitCmd(t, repoDir, nil, "config", "user.email", "alex@example.com")

	// 1. Eligible daytime commit authored with -0500 offset (2026-12-01 10:00 -0500 = 16:00 CET).
	commitFile(t, repoDir, "f1.txt", "1\n", "c1 daytime", "Alex", "alex@example.com", "2026-12-01 10:00:00 -0500")

	// 2. Eligible committer-align commit: AuthorDate off-hours in +0900 (2026-12-02 05:00 +0900 = 2026-12-01 21:00 CET),
	//    but CommitterDate daytime in +0000 (2026-12-02 12:00 +0000 = 13:00 CET).
	if err := os.WriteFile(filepath.Join(repoDir, "f2.txt"), []byte("2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repoDir, nil, "add", "f2.txt")
	runGitCmd(t, repoDir, []string{
		"GIT_AUTHOR_NAME=Alex",
		"GIT_AUTHOR_EMAIL=alex@example.com",
		"GIT_COMMITTER_NAME=Alex",
		"GIT_COMMITTER_EMAIL=alex@example.com",
		"GIT_AUTHOR_DATE=2026-12-02 05:00:00 +0900",
		"GIT_COMMITTER_DATE=2026-12-02 12:00:00 +0000",
	}, "commit", "-m", "c2 committer-only")

	// 3. Untouched descendant commit authored in -0700 on Saturday (must keep -0700 verbatim even though its parent SHA changes!).
	commitFile(t, repoDir, "f3.txt", "3\n", "c3 untouched descendant", "Alex", "alex@example.com", "2026-12-05 15:00:00 -0700")

	fixedNow := func() time.Time {
		return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	}

	// Run --dry-run in Europe/Berlin (+0100 in December).
	var dryOut, dryErr bytes.Buffer
	code := runCLI([]string{"--repo", repoDir, "--tz", "Europe/Berlin", "--normalize", "--dry-run"}, strings.NewReader(""), &dryOut, &dryErr, fixedNow)
	if code != 0 {
		t.Fatalf("dry-run failed: %s\n%s", dryOut.String(), dryErr.String())
	}

	// Apply in Europe/Berlin.
	var appOut, appErr bytes.Buffer
	code = runCLI([]string{"--repo", repoDir, "--tz", "Europe/Berlin", "--normalize", "--non-interactive"}, strings.NewReader(""), &appOut, &appErr, fixedNow)
	if code != 0 {
		t.Fatalf("apply failed: %s\n%s", appOut.String(), appErr.String())
	}

	// Verify dry-run planned lines match apply planned lines identically!
	extractPlanBlock := func(s string) string {
		start := strings.Index(s, "Planned changes")
		if start < 0 {
			return ""
		}
		rest := s[start:]
		if end := strings.Index(rest, "\nDry run complete"); end >= 0 {
			return strings.TrimSpace(rest[:end])
		}
		if end := strings.Index(rest, "\nApplied successfully!"); end >= 0 {
			return strings.TrimSpace(rest[:end])
		}
		return strings.TrimSpace(rest)
	}
	if gotDry, gotApp := extractPlanBlock(dryOut.String()), extractPlanBlock(appOut.String()); gotDry == "" || gotDry != gotApp {
		t.Fatalf("dry-run plan differed from applied plan:\nDRY:\n%s\nAPPLY:\n%s", gotDry, gotApp)
	}

	// Inspect raw git commit headers on all 3 rewritten commit objects:
	// - HEAD (c3, untouched descendant): both author and committer must still end with -0700!
	rawC3 := runGitCmd(t, repoDir, nil, "cat-file", "commit", "HEAD")
	for _, prefix := range []string{"author ", "committer "} {
		found := false
		for _, line := range strings.Split(rawC3, "\n") {
			if strings.HasPrefix(line, prefix) {
				found = true
				if !strings.HasSuffix(line, " -0700") {
					t.Fatalf("untouched descendant c3 %q header lost original -0700 offset: %q", prefix, line)
				}
			}
		}
		if !found {
			t.Fatalf("missing %s header in c3", prefix)
		}
	}

	// - HEAD~1 (c2, committer-align): author must preserve +0900, committer must be formatted in Europe/Berlin (+0100)!
	rawC2 := runGitCmd(t, repoDir, nil, "cat-file", "commit", "HEAD~1")
	for _, line := range strings.Split(rawC2, "\n") {
		if strings.HasPrefix(line, "author ") && !strings.HasSuffix(line, " +0900") {
			t.Fatalf("committer-align c2 author header lost original +0900 offset: %q", line)
		}
		if strings.HasPrefix(line, "committer ") && !strings.HasSuffix(line, " +0100") {
			t.Fatalf("committer-align c2 committer header not formatted in target +0100 tz: %q", line)
		}
	}

	// - HEAD~2 (c1, window-shift): both author and committer formatted in Europe/Berlin (+0100)!
	rawC1 := runGitCmd(t, repoDir, nil, "cat-file", "commit", "HEAD~2")
	for _, line := range strings.Split(rawC1, "\n") {
		if (strings.HasPrefix(line, "author ") || strings.HasPrefix(line, "committer ")) && !strings.HasSuffix(line, " +0100") {
			t.Fatalf("rewritten c1 header not formatted in target +0100 tz: %q", line)
		}
	}
}

func TestBurstsAndPausesPreservedAndSessionStartVaries(t *testing.T) {
	loc := time.UTC
	cfg := DefaultScheduleConfig(loc)

	// Day 1 (Tue Dec 1): 3-commit tight morning burst (<2m total), 5h pause, 2-commit afternoon burst (1m).
	// Day 2 (Wed Dec 2): short early-morning burst (08:45, 08:46).
	// Day 3 (Thu Dec 3): short late-afternoon burst (18:15, 18:16).
	commits := []Commit{
		makeCommit("d1-b1", mustTime(t, loc, "2026-12-01 10:00:00"), "burst1-1", true),
		makeCommit("d1-b2", mustTime(t, loc, "2026-12-01 10:00:45"), "burst1-2", true),
		makeCommit("d1-b3", mustTime(t, loc, "2026-12-01 10:02:00"), "burst1-3", true),
		makeCommit("d1-p1", mustTime(t, loc, "2026-12-01 15:10:00"), "burst2-1", true),
		makeCommit("d1-p2", mustTime(t, loc, "2026-12-01 15:11:00"), "burst2-2", true),

		makeCommit("d2-early1", mustTime(t, loc, "2026-12-02 08:45:00"), "early-1", true),
		makeCommit("d2-early2", mustTime(t, loc, "2026-12-02 08:46:00"), "early-2", true),

		makeCommit("d3-late1", mustTime(t, loc, "2026-12-03 18:15:00"), "late-1", true),
		makeCommit("d3-late2", mustTime(t, loc, "2026-12-03 18:16:00"), "late-2", true),
	}

	plan := PlanSchedule(commits, cfg)
	assertDateInvariants(t, commits, plan, cfg)

	// Verify tight bursts stay tight (>= 15s and <= 90s), not stretched to 12m+.
	g1 := plan.ByHash["d1-b2"].NewAuthorDate.Sub(plan.ByHash["d1-b1"].NewAuthorDate)
	g2 := plan.ByHash["d1-b3"].NewAuthorDate.Sub(plan.ByHash["d1-b2"].NewAuthorDate)
	g3 := plan.ByHash["d1-p2"].NewAuthorDate.Sub(plan.ByHash["d1-p1"].NewAuthorDate)
	for idx, g := range []time.Duration{g1, g2, g3} {
		if g < 15*time.Second || g > 90*time.Second {
			t.Errorf("burst gap %d = %v, expected tight burst in [15s, 90s]", idx, g)
		}
	}

	// Verify the 5h pause stays a distinct > 1h break in the evening.
	pauseGap := plan.ByHash["d1-p1"].NewAuthorDate.Sub(plan.ByHash["d1-b3"].NewAuthorDate)
	if pauseGap < time.Hour {
		t.Errorf("expected multi-hour pause to remain > 1h break, got %v", pauseGap)
	}

	// Verify single-burst days land at varied evening start times rather than always ~20:05.
	earlyStart := plan.ByHash["d2-early1"].NewAuthorDate
	lateStart := plan.ByHash["d3-late1"].NewAuthorDate
	if !earlyStart.Before(mustTime(t, loc, "2026-12-02 21:00:00")) {
		t.Errorf("expected early daytime session to land before 21:00, got %s", earlyStart.Format("15:04:05"))
	}
	if !lateStart.After(mustTime(t, loc, "2026-12-03 22:45:00")) {
		t.Errorf("expected late daytime session to land after 22:45, got %s", lateStart.Format("15:04:05"))
	}
}

func TestTodayBeforeWindowEndShiftsToPreWindowMorning(t *testing.T) {
	loc := time.UTC
	cfg := DefaultScheduleConfig(loc)
	cfg.Now = mustTime(t, loc, "2026-12-04 14:30:00") // Friday 14:30 (before 20:00)

	commits := []Commit{
		makeCommit("thu-1", mustTime(t, loc, "2026-12-03 11:00:00"), "yesterday daytime", true),
		makeCommit("fri-1", mustTime(t, loc, "2026-12-04 09:15:00"), "today morning", true),
		makeCommit("fri-2", mustTime(t, loc, "2026-12-04 12:30:00"), "today midday", true),
		makeCommit("fri-3", mustTime(t, loc, "2026-12-04 14:15:00"), "today early afternoon", true),
	}
	for i := 1; i < len(commits); i++ {
		commits[i].Parents = []string{commits[i-1].Hash}
	}

	plan := PlanSchedule(commits, cfg)
	assertDateInvariants(t, commits, plan, cfg)

	// Yesterday still shifts to yesterday evening (20:00..23:59).
	thuNew := plan.ByHash["thu-1"].NewAuthorDate
	if thuNew.Before(mustTime(t, loc, "2026-12-03 20:00:00")) || thuNew.After(mustTime(t, loc, "2026-12-03 23:59:59")) {
		t.Fatalf("expected yesterday commit in [20:00, 23:59:59], got %s", thuNew)
	}

	// Today's commits shift into today's pre-window morning [00:00:00, 07:59:59] (never in the future!).
	dayStart := mustTime(t, loc, "2026-12-04 00:00:00")
	winStart := mustTime(t, loc, "2026-12-04 08:00:00")
	var prev time.Time
	for i, h := range []string{"fri-1", "fri-2", "fri-3"} {
		got := plan.ByHash[h].NewAuthorDate
		if got.Before(dayStart) || !got.Before(winStart) {
			t.Fatalf("commit %s (%s) outside [00:00:00, 08:00:00)", h, got)
		}
		if i > 0 && !got.After(prev) {
			t.Fatalf("commit %s (%s) not strictly after %s", h, got, prev)
		}
		prev = got
	}

	// Simulate making two more commits later that afternoon (16:00 and 16:45) and running again at 17:30:
	// already-normalized morning commits remain untouched, and new commits land after them in < 08:00!
	var laterCommits []Commit
	for _, c := range commits {
		ac := c
		if ch, ok := plan.ByHash[c.Hash]; ok {
			ac.AuthorDate = ch.NewAuthorDate
			ac.CommitterDate = ch.NewCommitterDate
		}
		laterCommits = append(laterCommits, ac)
	}
	c4 := makeCommit("fri-4", mustTime(t, loc, "2026-12-04 16:00:00"), "later afternoon 1", true)
	c4.Parents = []string{"fri-3"}
	c5 := makeCommit("fri-5", mustTime(t, loc, "2026-12-04 16:45:00"), "later afternoon 2", true)
	c5.Parents = []string{"fri-4"}
	laterCommits = append(laterCommits, c4, c5)

	cfgLater := cfg
	cfgLater.Now = mustTime(t, loc, "2026-12-04 17:30:00")
	planLater := PlanSchedule(laterCommits, cfgLater)
	assertDateInvariants(t, laterCommits, planLater, cfgLater)

	for _, earlier := range []string{"thu-1", "fri-1", "fri-2", "fri-3"} {
		if _, touched := planLater.ByHash[earlier]; touched {
			t.Errorf("expected already-normalized %s to remain untouched on second midday run", earlier)
		}
	}
	fri4New := planLater.ByHash["fri-4"].NewAuthorDate
	fri5New := planLater.ByHash["fri-5"].NewAuthorDate
	if !fri4New.After(prev) || !fri5New.After(fri4New) || !fri5New.Before(winStart) {
		t.Fatalf("expected second midday batch (%s, %s) in (%s, 08:00)", fri4New, fri5New, prev)
	}
}

func TestTodayAfterWindowEndCappedAtNow(t *testing.T) {
	loc := time.UTC
	cfg := DefaultScheduleConfig(loc)
	now := mustTime(t, loc, "2026-12-04 21:15:00") // Friday 21:15 (after 20:00, before 23:59)
	cfg.Now = now

	commits := []Commit{
		makeCommit("e1", mustTime(t, loc, "2026-12-04 10:00:00"), "morning", true),
		makeCommit("e2", mustTime(t, loc, "2026-12-04 15:00:00"), "afternoon", true),
		makeCommit("e3", mustTime(t, loc, "2026-12-04 19:20:00"), "early evening", true),
	}

	plan := PlanSchedule(commits, cfg)
	assertDateInvariants(t, commits, plan, cfg)

	winEnd := mustTime(t, loc, "2026-12-04 20:00:00")
	for _, h := range []string{"e1", "e2", "e3"} {
		got := plan.ByHash[h].NewAuthorDate
		if got.Before(winEnd) || got.After(now) {
			t.Fatalf("expected %s inside [20:00:00, %s], got %s", h, now.Format("15:04:05"), got.Format("15:04:05"))
		}
	}
}

func TestTodayImmovableParentConflictSkipsWithWarning(t *testing.T) {
	loc := time.UTC
	cfg := DefaultScheduleConfig(loc)
	cfg.Now = mustTime(t, loc, "2026-12-04 14:30:00")

	commits := []Commit{
		makeCommit("thu-ok", mustTime(t, loc, "2026-12-03 11:00:00"), "yesterday ok", true),
		{
			Hash: "bob-today", Parents: []string{"thu-ok"}, AuthorEmail: "bob@example.com",
			AuthorDate: mustTime(t, loc, "2026-12-04 11:00:00"), CommitterDate: mustTime(t, loc, "2026-12-04 11:00:00"),
			Subject: "teammate midday commit", InRange: true, AuthorMatches: false,
		},
		{
			Hash: "mine-blocked", Parents: []string{"bob-today"}, AuthorEmail: "dev@example.com",
			AuthorDate: mustTime(t, loc, "2026-12-04 13:00:00"), CommitterDate: mustTime(t, loc, "2026-12-04 13:00:00"),
			Subject: "our child commit after teammate", InRange: true, AuthorMatches: true,
		},
	}

	plan := PlanSchedule(commits, cfg)
	if _, ok := plan.ByHash["thu-ok"]; !ok {
		t.Fatalf("expected yesterday commit thu-ok to still be normalized")
	}
	if _, touched := plan.ByHash["mine-blocked"]; touched {
		t.Fatalf("expected mine-blocked to be skipped when immovable parent is at 11:00 today before 20:00")
	}
	if len(plan.Warnings) == 0 || !strings.Contains(plan.Warnings[0], "skipping commit mine-bl") {
		t.Fatalf("expected clear skip warning for mine-blocked, got warnings: %+v", plan.Warnings)
	}
}

func TestEndToEndMiddayNormalizeNeverProducesFutureTimestamps(t *testing.T) {
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "midday")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repoDir, nil, "init", "-b", "main")
	runGitCmd(t, repoDir, nil, "config", "user.name", "Alex")
	runGitCmd(t, repoDir, nil, "config", "user.email", "alex@example.com")

	commitFile(t, repoDir, "a.txt", "1\n", "thu daytime", "Alex", "alex@example.com", "2026-12-03 14:20:00 +0000")
	commitFile(t, repoDir, "b.txt", "2\n", "fri morning", "Alex", "alex@example.com", "2026-12-04 09:40:00 +0000")
	commitFile(t, repoDir, "c.txt", "3\n", "fri midday", "Alex", "alex@example.com", "2026-12-04 13:10:00 +0000")

	now := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)
	fixedNow := func() time.Time { return now }

	var dryOut, dryErr bytes.Buffer
	if code := runCLI([]string{"--repo", repoDir, "--tz", "UTC", "--normalize", "--dry-run"}, strings.NewReader(""), &dryOut, &dryErr, fixedNow); code != 0 {
		t.Fatalf("dry-run failed: %s\n%s", dryOut.String(), dryErr.String())
	}

	var appOut, appErr bytes.Buffer
	if code := runCLI([]string{"--repo", repoDir, "--tz", "UTC", "--normalize", "--non-interactive"}, strings.NewReader(""), &appOut, &appErr, fixedNow); code != 0 {
		t.Fatalf("apply failed: %s\n%s", appOut.String(), appErr.String())
	}

	repo, err := OpenGitRepo(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	rewritten, err := repo.LoadCommits(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultScheduleConfig(time.UTC)
	var prevComm time.Time
	for i, c := range rewritten {
		if c.AuthorDate.After(now) || c.CommitterDate.After(now) {
			t.Fatalf("commit %d (%s) placed in the future after %s: author=%s committer=%s",
				i, c.Subject, now, c.AuthorDate.UTC(), c.CommitterDate.UTC())
		}
		if cfg.IsInWindow(c.AuthorDate) || cfg.IsInWindow(c.CommitterDate) {
			t.Fatalf("commit %d (%s) still inside quiet window: author=%s committer=%s",
				i, c.Subject, c.AuthorDate.UTC(), c.CommitterDate.UTC())
		}
		if i > 0 && c.CommitterDate.Before(prevComm) {
			t.Fatalf("commit %d CommitterDate (%s) < parent (%s)", i, c.CommitterDate.UTC(), prevComm.UTC())
		}
		prevComm = c.CommitterDate
	}
}

func TestWeeksFlagScanningAndExclusivity(t *testing.T) {
	nyLoc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// Verify StartOfWeeksWindow across DST spring-forward keeps Monday 00:00:00 local time.
	ref := mustTime(t, nyLoc, "2026-03-11 15:00:00") // Wed after DST change (2026-03-08)
	if got, want := StartOfWeeksWindow(ref, 1), mustTime(t, nyLoc, "2026-03-09 00:00:00"); !got.Equal(want) {
		t.Fatalf("StartOfWeeksWindow(1) = %s, want %s", got, want)
	}
	if got, want := StartOfWeeksWindow(ref, 2), mustTime(t, nyLoc, "2026-03-02 00:00:00"); !got.Equal(want) {
		t.Fatalf("StartOfWeeksWindow(2) = %s, want %s", got, want)
	}

	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "weeksrepo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repoDir, nil, "init", "-b", "main")
	runGitCmd(t, repoDir, nil, "config", "user.name", "Alex")
	runGitCmd(t, repoDir, nil, "config", "user.email", "alex@example.com")

	// Three distinct ISO weeks relative to Sat 2026-12-05 (current week starts Mon 2026-11-30):
	// - 2 weeks ago (W47, Mon 2026-11-16 .. Sun 2026-11-22): 1 daytime commit
	// - previous week (W48, Mon 2026-11-23 .. Sun 2026-11-29): 2 daytime commits
	// - this week (W49, Mon 2026-11-30 .. Sun 2026-12-06): 1 daytime commit
	commitFile(t, repoDir, "w1.txt", "1\n", "two weeks ago", "Alex", "alex@example.com", "2026-11-18 11:00:00 +0000")
	commitFile(t, repoDir, "w2.txt", "2\n", "prev week 1", "Alex", "alex@example.com", "2026-11-23 00:05:00 +0000") // Mon 00:05 (off-hours, inside W48)
	commitFile(t, repoDir, "w3.txt", "3\n", "prev week 2", "Alex", "alex@example.com", "2026-11-25 14:00:00 +0000") // Wed 14:00 (in-window, W48)
	commitFile(t, repoDir, "w4.txt", "4\n", "this week", "Alex", "alex@example.com", "2026-12-02 10:30:00 +0000")   // Wed 10:30 (in-window, W49)

	fixedNow := func() time.Time {
		return time.Date(2026, 12, 5, 22, 0, 0, 0, time.UTC)
	}

	// 1. Mutual exclusivity and bounds errors (exit code 2).
	for _, badArgs := range [][]string{
		{"--repo", repoDir, "--weeks", "2", "--since", "2026-11-01"},
		{"--repo", repoDir, "--weeks", "1", "--until", "2026-12-05"},
		{"--repo", repoDir, "--normalize", "--weeks", "2", "--since", "2026-11-01"},
		{"--repo", repoDir, "--normalize", "--weeks", "2", "--until", "2026-12-05"},
		{"--repo", repoDir, "--weeks", "0"},
		{"--repo", repoDir, "--normalize", "--weeks", "-1"},
	} {
		var outB, errB bytes.Buffer
		if code := runCLI(badArgs, strings.NewReader(""), &outB, &errB, fixedNow); code != 2 {
			t.Fatalf("expected exit 2 for %v, got %d (stderr: %s)", badArgs, code, errB.String())
		}
	}

	// 2. Stats mode: --weeks 1 (1 commit), --weeks 2 (3 commits), --weeks 3 (4 commits).
	for _, tc := range []struct {
		weeks       string
		wantCommits string
	}{
		{"1", "Commits: 1 ("},
		{"2", "Commits: 3 ("},
		{"3", "Commits: 4 ("},
	} {
		var outB, errB bytes.Buffer
		if code := runCLI([]string{"--repo", repoDir, "--tz", "UTC", "--weeks", tc.weeks}, strings.NewReader(""), &outB, &errB, fixedNow); code != 0 {
			t.Fatalf("stats --weeks %s failed: %s", tc.weeks, errB.String())
		}
		if !strings.Contains(outB.String(), tc.wantCommits) {
			t.Fatalf("stats --weeks %s missing %q in:\n%s", tc.weeks, tc.wantCommits, outB.String())
		}
	}

	// 3. Normalize mode: --weeks 1 (1 in-window commit), --weeks 2 (2 in-window commits), --weeks 3 (3 in-window commits).
	for _, tc := range []struct {
		weeks       string
		wantPlanned string
	}{
		{"1", "Planned changes (1 commit(s) across 1 day(s))"},
		{"2", "Planned changes (2 commit(s) across 2 day(s))"},
		{"3", "Planned changes (3 commit(s) across 3 day(s))"},
	} {
		var outB, errB bytes.Buffer
		if code := runCLI([]string{"--repo", repoDir, "--tz", "UTC", "--normalize", "--dry-run", "--weeks", tc.weeks}, strings.NewReader(""), &outB, &errB, fixedNow); code != 0 {
			t.Fatalf("normalize --weeks %s failed: %s", tc.weeks, errB.String())
		}
		if !strings.Contains(outB.String(), tc.wantPlanned) {
			t.Fatalf("normalize --weeks %s missing %q in:\n%s", tc.weeks, tc.wantPlanned, outB.String())
		}
	}
}

func TestLoadCommitsNumstatAndDetachedForceNotice(t *testing.T) {
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "numstatrepo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repoDir, nil, "init", "-b", "main")
	runGitCmd(t, repoDir, nil, "config", "user.name", "Alex")
	runGitCmd(t, repoDir, nil, "config", "user.email", "alex@example.com")

	// Commit 1: 4 lines added, 0 removed.
	commitFile(t, repoDir, "code.txt", "l1\nl2\nl3\nl4\n", "add 4 lines", "Alex", "alex@example.com", "2026-12-01 21:00:00 +0000")
	// Commit 2 (in-window): replace 2 lines and add 1 -> +3 / -2.
	head := commitFile(t, repoDir, "code.txt", "l1\nnew2\nnew3\nl4\nl5\n", "edit lines daytime", "Alex", "alex@example.com", "2026-12-02 14:00:00 +0000")

	repo, err := OpenGitRepo(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	commits, err := repo.LoadCommits(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 2 {
		t.Fatalf("len(commits) = %d, want 2", len(commits))
	}
	if commits[0].LinesAdded != 4 || commits[0].LinesRemoved != 0 {
		t.Fatalf("commit 0 numstat = +%d/-%d, want +4/-0", commits[0].LinesAdded, commits[0].LinesRemoved)
	}
	if commits[1].LinesAdded != 3 || commits[1].LinesRemoved != 2 {
		t.Fatalf("commit 1 numstat = +%d/-%d, want +3/-2", commits[1].LinesAdded, commits[1].LinesRemoved)
	}

	// Detach HEAD and verify default stats reports --force required due to detached HEAD.
	runGitCmd(t, repoDir, nil, "checkout", "--detach", head)
	fixedNow := func() time.Time {
		return time.Date(2026, 12, 5, 22, 0, 0, 0, time.UTC)
	}
	var outB, errB bytes.Buffer
	if code := runCLI([]string{"--repo", repoDir, "--tz", "UTC"}, strings.NewReader(""), &outB, &errB, fixedNow); code != 0 {
		t.Fatalf("detached stats failed: %s", errB.String())
	}
	if !strings.Contains(outB.String(), "Lines: +7 / -2") {
		t.Fatalf("expected aggregated +7 / -2 diffstat in output:\n%s", outB.String())
	}
	if !strings.Contains(outB.String(), "! 1 commit(s) need normalizing (--normalize --force required: detached HEAD)") {
		t.Fatalf("expected detached HEAD --force notice in output:\n%s", outB.String())
	}
}
