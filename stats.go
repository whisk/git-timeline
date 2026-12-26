package main

import (
	"fmt"
	"io"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// WeekBucket holds the commit count for a single ISO week.
type WeekBucket struct {
	Year  int
	Week  int
	Start time.Time
	Count int
}

// TimelineStats aggregates commit timestamp metrics for a repository view.
type TimelineStats struct {
	TotalCommits int
	ActiveDays   int
	FirstCommit  time.Time
	LastCommit   time.Time
	Hourly       [24]int
	Weekday      [7]int // 0=Mon .. 6=Sun
	Weekly       []WeekBucket
	PeakHour     int
	PeakHourCnt  int
	PeakWeekday  int // 0=Mon .. 6=Sun
	PeakWeekCnt  int
}

// ComputeTimelineStats computes hourly, weekday, and weekly commit buckets in loc
// for all commits matching InRange and AuthorMatches.
func ComputeTimelineStats(commits []Commit, loc *time.Location) TimelineStats {
	if loc == nil {
		loc = time.Local
	}
	var st TimelineStats
	activeDays := make(map[string]struct{})
	weekCounts := make(map[string]*WeekBucket)

	for _, c := range commits {
		if !c.InRange || !c.AuthorMatches {
			continue
		}
		lt := c.AuthorDate.In(loc)
		st.TotalCommits++

		if st.FirstCommit.IsZero() || lt.Before(st.FirstCommit) {
			st.FirstCommit = lt
		}
		if st.LastCommit.IsZero() || lt.After(st.LastCommit) {
			st.LastCommit = lt
		}

		activeDays[lt.Format("2006-01-02")] = struct{}{}
		st.Hourly[lt.Hour()]++

		// Map time.Weekday (Sun=0..Sat=6) -> Mon=0..Sun=6.
		wdIdx := (int(lt.Weekday()) + 6) % 7
		st.Weekday[wdIdx]++

		isoYear, isoWeek := lt.ISOWeek()
		wkKey := fmt.Sprintf("%04d-W%02d", isoYear, isoWeek)
		wb, ok := weekCounts[wkKey]
		if !ok {
			wb = &WeekBucket{
				Year:  isoYear,
				Week:  isoWeek,
				Start: StartOfISOWeek(lt),
			}
			weekCounts[wkKey] = wb
		}
		wb.Count++
	}

	st.ActiveDays = len(activeDays)

	for h, cnt := range st.Hourly {
		if cnt > st.PeakHourCnt {
			st.PeakHourCnt = cnt
			st.PeakHour = h
		}
	}
	for d, cnt := range st.Weekday {
		if cnt > st.PeakWeekCnt {
			st.PeakWeekCnt = cnt
			st.PeakWeekday = d
		}
	}

	if len(weekCounts) > 0 {
		st.Weekly = make([]WeekBucket, 0, len(weekCounts))
		for _, wb := range weekCounts {
			st.Weekly = append(st.Weekly, *wb)
		}
		sort.Slice(st.Weekly, func(i, j int) bool {
			return st.Weekly[i].Start.Before(st.Weekly[j].Start)
		})
	}

	return st
}

// RenderOptions controls how the ASCII timeline report is formatted.
type RenderOptions struct {
	RepoRoot   string
	Branch     string
	AuthorDesc string
	WindowDesc string
	TZLabel    string
	UseColor   bool
	MaxWeeks   int // default 8 when <= 0
}

type ansiPalette struct {
	reset  string
	bold   string
	dim    string
	cyan   string
	green  string
	yellow string
}

func getPalette(useColor bool) ansiPalette {
	if !useColor {
		return ansiPalette{}
	}
	return ansiPalette{
		reset:  "\033[0m",
		bold:   "\033[1m",
		dim:    "\033[2m",
		cyan:   "\033[36m",
		green:  "\033[32m",
		yellow: "\033[33m",
	}
}

var weekdayLabels = [7]string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}
var weekdayFullNames = [7]string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"}

// RenderTimelineStats writes a formatted ASCII report of hourly, weekday, and weekly commit activity.
func RenderTimelineStats(w io.Writer, st TimelineStats, opts RenderOptions) {
	p := getPalette(opts.UseColor)
	repoName := filepath.Base(opts.RepoRoot)
	if repoName == "" || repoName == "." {
		repoName = opts.RepoRoot
	}

	fmt.Fprintf(w, "%sgit-timeline %s%s  %s%s (%s)%s\n", p.bold, displayVersion(), p.reset, p.cyan, repoName, opts.Branch, p.reset)
	fmt.Fprintf(w, "%sWindow:%s %s [%s]   %sAuthor:%s %s\n",
		p.dim, p.reset, opts.WindowDesc, opts.TZLabel,
		p.dim, p.reset, opts.AuthorDesc,
	)

	if st.TotalCommits == 0 {
		fmt.Fprintf(w, "\nNo commits matched the selected filters.\n")
		return
	}

	avgPerDay := float64(st.TotalCommits) / float64(st.ActiveDays)
	peakHourPct := 100.0 * float64(st.PeakHourCnt) / float64(st.TotalCommits)
	peakDayPct := 100.0 * float64(st.PeakWeekCnt) / float64(st.TotalCommits)

	fmt.Fprintf(w, "\n%sSummary%s\n", p.bold, p.reset)
	fmt.Fprintf(w, "  Commits:     %s%d%s across %s%d%s active day(s) (%.1f/day)\n",
		p.bold, st.TotalCommits, p.reset, p.bold, st.ActiveDays, p.reset, avgPerDay)
	fmt.Fprintf(w, "  Date span:   %s .. %s\n",
		st.FirstCommit.Format("2006-01-02"), st.LastCommit.Format("2006-01-02"))
	fmt.Fprintf(w, "  Peak hour:   %02d:00-%02d:59 (%d commits, %.1f%%)\n",
		st.PeakHour, st.PeakHour, st.PeakHourCnt, peakHourPct)
	fmt.Fprintf(w, "  Peak day:    %s (%d commits, %.1f%%)\n",
		weekdayFullNames[st.PeakWeekday], st.PeakWeekCnt, peakDayPct)

	// Hourly distribution (00:00 .. 23:00).
	const hourBarWidth = 36
	fmt.Fprintf(w, "\n%sHourly Distribution (00-23, %s)%s\n", p.bold, opts.TZLabel, p.reset)
	for h := 0; h < 24; h++ {
		cnt := st.Hourly[h]
		pct := 100.0 * float64(cnt) / float64(st.TotalCommits)
		bar := renderBar(cnt, st.PeakHourCnt, hourBarWidth)
		barColor := barTone(cnt, st.PeakHourCnt, p)
		fmt.Fprintf(w, "  %02d:00  %s%-*s%s  %4d  %5.1f%%\n",
			h, barColor, hourBarWidth, bar, p.reset, cnt, pct)
	}

	// Weekday distribution (Mon .. Sun).
	const dayBarWidth = 28
	fmt.Fprintf(w, "\n%sDay-of-Week Distribution%s\n", p.bold, p.reset)
	for d := 0; d < 7; d++ {
		cnt := st.Weekday[d]
		pct := 100.0 * float64(cnt) / float64(st.TotalCommits)
		bar := renderBar(cnt, st.PeakWeekCnt, dayBarWidth)
		barColor := barTone(cnt, st.PeakWeekCnt, p)
		fmt.Fprintf(w, "  %s    %s%-*s%s  %4d  %5.1f%%\n",
			weekdayLabels[d], barColor, dayBarWidth, bar, p.reset, cnt, pct)
	}

	// Recent weekly buckets when spanning multiple weeks.
	if len(st.Weekly) > 1 {
		maxWeeks := opts.MaxWeeks
		if maxWeeks <= 0 {
			maxWeeks = 8
		}
		weeks := st.Weekly
		if len(weeks) > maxWeeks {
			weeks = weeks[len(weeks)-maxWeeks:]
		}
		maxWkCnt := 0
		for _, wb := range weeks {
			if wb.Count > maxWkCnt {
				maxWkCnt = wb.Count
			}
		}
		const weekBarWidth = 24
		fmt.Fprintf(w, "\n%sRecent Weekly Activity (last %d active week(s))%s\n", p.bold, len(weeks), p.reset)
		for _, wb := range weeks {
			bar := renderBar(wb.Count, maxWkCnt, weekBarWidth)
			barColor := barTone(wb.Count, maxWkCnt, p)
			fmt.Fprintf(w, "  %04d-W%02d  %s%-*s%s  %4d\n",
				wb.Year, wb.Week, barColor, weekBarWidth, bar, p.reset, wb.Count)
		}
	}
}

var fractionalBlocks = [8]rune{' ', '▏', '▎', '▍', '▌', '▋', '▊', '▉'}

// renderBar builds a smooth Unicode block bar scaled to maxWidth columns.
func renderBar(value, maxVal, maxWidth int) string {
	if value <= 0 || maxVal <= 0 || maxWidth <= 0 {
		return "·"
	}
	exact := float64(value) / float64(maxVal) * float64(maxWidth)
	full := int(math.Floor(exact))
	rem := int(math.Round((exact - float64(full)) * 8))
	if rem == 8 {
		full++
		rem = 0
	}
	if full > maxWidth {
		full = maxWidth
		rem = 0
	}

	var b strings.Builder
	for i := 0; i < full; i++ {
		b.WriteRune('█')
	}
	if full < maxWidth && rem > 0 {
		b.WriteRune(fractionalBlocks[rem])
	}
	if b.Len() == 0 {
		b.WriteRune('▏')
	}
	return b.String()
}

func barTone(value, maxVal int, p ansiPalette) string {
	if p.reset == "" {
		return ""
	}
	if value <= 0 || maxVal <= 0 {
		return p.dim
	}
	ratio := float64(value) / float64(maxVal)
	switch {
	case ratio >= 0.85:
		return p.yellow
	case ratio >= 0.45:
		return p.green
	default:
		return p.cyan
	}
}
