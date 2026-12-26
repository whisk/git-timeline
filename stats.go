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

// AuthorSummary holds aggregated commit and line stats for a single author.
type AuthorSummary struct {
	Name    string
	Email   string
	Commits int
	Added   int
	Removed int
}

// DayActivity holds aggregated activity for a single local calendar day.
type DayActivity struct {
	Date    time.Time // 00:00:00 in loc
	Commits int
	Added   int
	Removed int
}

// TimeBucket represents one horizontal column in the combined vertical activity chart.
type TimeBucket struct {
	Start   time.Time
	End     time.Time
	Commits int
	Added   int
	Removed int
}

// NormalizeNotice describes commits in the current window that need timestamp normalization.
type NormalizeNotice struct {
	Count      int
	NeedsForce bool
	ForceWhy   string
}

// TimelineStats aggregates commit timestamp and diffstat metrics for a repository view.
type TimelineStats struct {
	TotalCommits int
	TotalAdded   int
	TotalRemoved int
	ActiveDays   int
	FirstCommit  time.Time
	LastCommit   time.Time
	Hourly       [24]int
	Weekday      [7]int // 0=Mon .. 6=Sun
	Weekly       []WeekBucket
	Daily        map[string]DayActivity // keyed by "YYYY-MM-DD"
	Authors      []AuthorSummary
	PeakHour     int
	PeakHourCnt  int
	PeakWeekday  int // 0=Mon .. 6=Sun
	PeakWeekCnt  int
}

// ComputeTimelineStats computes commit, line-diff, author, and daily/hourly/weekday metrics in loc
// for all commits matching InRange and AuthorMatches.
func ComputeTimelineStats(commits []Commit, loc *time.Location) TimelineStats {
	if loc == nil {
		loc = time.Local
	}
	st := TimelineStats{
		Daily: make(map[string]DayActivity),
	}
	weekCounts := make(map[string]*WeekBucket)
	authorByKey := make(map[string]*AuthorSummary)

	for _, c := range commits {
		if !c.InRange || !c.AuthorMatches {
			continue
		}
		lt := c.AuthorDate.In(loc)
		st.TotalCommits++
		st.TotalAdded += c.LinesAdded
		st.TotalRemoved += c.LinesRemoved

		if st.FirstCommit.IsZero() || lt.Before(st.FirstCommit) {
			st.FirstCommit = lt
		}
		if st.LastCommit.IsZero() || lt.After(st.LastCommit) {
			st.LastCommit = lt
		}

		dayKey := lt.Format("2006-01-02")
		da, exists := st.Daily[dayKey]
		if !exists {
			y, m, d := lt.Date()
			da = DayActivity{Date: time.Date(y, m, d, 0, 0, 0, 0, loc)}
		}
		da.Commits++
		da.Added += c.LinesAdded
		da.Removed += c.LinesRemoved
		st.Daily[dayKey] = da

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

		email := strings.TrimSpace(c.AuthorEmail)
		name := strings.TrimSpace(c.AuthorName)
		aKey := strings.ToLower(name)
		if aKey == "" {
			aKey = strings.ToLower(email)
		}
		as, ok := authorByKey[aKey]
		if !ok {
			as = &AuthorSummary{
				Name:  name,
				Email: email,
			}
			authorByKey[aKey] = as
		} else {
			if as.Name == "" && name != "" {
				as.Name = name
			}
			if as.Email == "" && email != "" {
				as.Email = email
			}
		}
		as.Commits++
		as.Added += c.LinesAdded
		as.Removed += c.LinesRemoved
	}

	st.ActiveDays = len(st.Daily)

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

	if len(authorByKey) > 0 {
		st.Authors = make([]AuthorSummary, 0, len(authorByKey))
		for _, as := range authorByKey {
			st.Authors = append(st.Authors, *as)
		}
		sort.Slice(st.Authors, func(i, j int) bool {
			if st.Authors[i].Commits != st.Authors[j].Commits {
				return st.Authors[i].Commits > st.Authors[j].Commits
			}
			li := st.Authors[i].Added + st.Authors[i].Removed
			lj := st.Authors[j].Added + st.Authors[j].Removed
			if li != lj {
				return li > lj
			}
			return strings.ToLower(st.Authors[i].Email) < strings.ToLower(st.Authors[j].Email)
		})
	}

	return st
}

// RenderOptions controls how the ASCII timeline report is formatted.
type RenderOptions struct {
	RepoRoot        string
	Branch          string
	AuthorDesc      string
	AuthorFiltered  bool
	WindowDesc      string
	WindowStart     time.Time
	WindowEnd       time.Time
	TZLabel         string
	UseColor        bool
	TermWidth       int // autodetected terminal columns; 0 uses compact fallback
	TopAuthorsLimit int // default 5 when <= 0
	NormNotice      NormalizeNotice
}

type ansiPalette struct {
	reset   string
	bold    string
	dim     string
	red     string
	boldRed string
	green   string
	yellow  string
	cyan    string
}

func getPalette(useColor bool) ansiPalette {
	if !useColor {
		return ansiPalette{}
	}
	return ansiPalette{
		reset:   "\033[0m",
		bold:    "\033[1m",
		dim:     "\033[2m",
		red:     "\033[31m",
		boldRed: "\033[1;31m",
		green:   "\033[32m",
		yellow:  "\033[33m",
		cyan:    "\033[36m",
	}
}

var weekdayLabels = [7]string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

const (
	// defaultPlotWidth is the chart plot width when terminal width cannot be detected (< 40 cols).
	defaultPlotWidth = 35
	minPlotWidth     = 14
	maxPlotWidthCap  = 86
	leftAxisMargin   = 10 // "  +1.2k ┤ "
	rightAxisMargin  = 8  // " ├ 1.2k"
)

func resolvePlotWidth(termWidth int) int {
	if termWidth <= 0 {
		return defaultPlotWidth
	}
	w := termWidth - leftAxisMargin - rightAxisMargin
	if w < minPlotWidth {
		return minPlotWidth
	}
	if w > maxPlotWidthCap {
		return maxPlotWidthCap
	}
	return w
}

// RenderTimelineStats writes a compact ASCII report featuring a combined vertical flamegraph-style
// activity chart (+added, commits, -removed), optional top committers, and optional normalization notice.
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
		renderNormalizeNotice(w, opts.NormNotice, p)
		return
	}

	avgPerDay := float64(st.TotalCommits) / float64(st.ActiveDays)
	fmt.Fprintf(w, "  %sCommits:%s %s%d%s (%d active days, %.1f/day)   %sLines:%s %s+%s%s / %s-%s%s   %sPeak:%s %s %02d:00\n",
		p.dim, p.reset, p.bold, st.TotalCommits, p.reset, st.ActiveDays, avgPerDay,
		p.dim, p.reset, p.green, formatCompactInt(st.TotalAdded), p.reset, p.red, formatCompactInt(st.TotalRemoved), p.reset,
		p.dim, p.reset, weekdayLabels[st.PeakWeekday], st.PeakHour,
	)

	plotWidth := resolvePlotWidth(opts.TermWidth)
	buckets := buildTimeBuckets(st, opts.WindowStart, opts.WindowEnd, plotWidth)
	renderCombinedMultiBarChart(w, buckets, p)

	if !opts.AuthorFiltered && len(st.Authors) > 0 {
		limit := opts.TopAuthorsLimit
		if limit <= 0 {
			limit = 5
		}
		renderTopAuthors(w, st.Authors, st.TotalCommits, limit, plotWidth, p)
	}

	renderNormalizeNotice(w, opts.NormNotice, p)
}

func renderNormalizeNotice(w io.Writer, notice NormalizeNotice, p ansiPalette) {
	if notice.Count <= 0 {
		return
	}
	if notice.NeedsForce {
		why := notice.ForceWhy
		if why == "" {
			why = "already on remote"
		}
		fmt.Fprintf(w, "\n%s! %d commit(s) need normalizing (--normalize --force required: %s)%s\n",
			p.boldRed, notice.Count, why, p.reset)
		return
	}
	fmt.Fprintf(w, "\n%s! %d commit(s) need normalizing (run with --normalize)%s\n",
		p.boldRed, notice.Count, p.reset)
}

// buildTimeBuckets groups daily activity across [start..end] into 2-bar units ("██ ")
// fitting within plotWidth columns (3*N - 1 <= plotWidth).
func buildTimeBuckets(st TimelineStats, winStart, winEnd time.Time, plotWidth int) []TimeBucket {
	loc := st.FirstCommit.Location()
	if loc == nil {
		loc = time.Local
	}
	midnight := func(t time.Time) time.Time {
		lt := t.In(loc)
		y, m, d := lt.Date()
		return time.Date(y, m, d, 0, 0, 0, 0, loc)
	}

	firstDay := midnight(st.FirstCommit)
	lastDay := midnight(st.LastCommit)
	if !winStart.IsZero() {
		ws := midnight(winStart)
		if ws.Before(firstDay) {
			firstDay = ws
		}
	}
	if !winEnd.IsZero() {
		we := midnight(winEnd)
		if we.After(lastDay) {
			lastDay = we
		}
	}

	var days []time.Time
	for cur := firstDay; !cur.After(lastDay); cur = cur.AddDate(0, 0, 1) {
		days = append(days, cur)
		if len(days) > 36600 { // defensive cap (100 years)
			break
		}
	}
	if len(days) == 0 {
		days = []time.Time{firstDay}
	}

	maxBuckets := (plotWidth + 1) / 3
	if maxBuckets < 1 {
		maxBuckets = 1
	}

	numDays := len(days)
	numBuckets := numDays
	if numBuckets > maxBuckets {
		numBuckets = maxBuckets
	}
	buckets := make([]TimeBucket, numBuckets)
	for i, d := range days {
		bIdx := (i * numBuckets) / numDays
		if buckets[bIdx].Start.IsZero() {
			buckets[bIdx].Start = d
		}
		buckets[bIdx].End = d
		if da, ok := st.Daily[d.Format("2006-01-02")]; ok {
			buckets[bIdx].Commits += da.Commits
			buckets[bIdx].Added += da.Added
			buckets[bIdx].Removed += da.Removed
		}
	}
	return buckets
}

var upwardBlocks = [9]rune{' ', '▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}
var downwardBlocks = [4]rune{' ', '▔', '▀', '█'}

// renderCombinedMultiBarChart renders side-by-side 2-bar units for each time bucket:
//   - Left bar:  +added lines (green, upward) and -removed lines (red, downward)
//   - Right bar: number of commits (cyan, upward)
func renderCombinedMultiBarChart(w io.Writer, buckets []TimeBucket, p ansiPalette) {
	if len(buckets) == 0 {
		return
	}

	maxAdded, maxRemoved, maxCommits := 0, 0, 0
	for _, b := range buckets {
		if b.Added > maxAdded {
			maxAdded = b.Added
		}
		if b.Removed > maxRemoved {
			maxRemoved = b.Removed
		}
		if b.Commits > maxCommits {
			maxCommits = b.Commits
		}
	}

	upRows := 4
	if maxAdded == 0 && maxCommits <= 1 {
		upRows = 2
	}
	downRows := 3
	if maxRemoved == 0 {
		downRows = 1
	}

	fmt.Fprintf(w, "\n%sActivity%s %s(%s+added%s & %s-removed%s | %scommits%s)%s\n",
		p.bold, p.reset,
		p.dim, p.green, p.dim, p.red, p.dim, p.cyan, p.dim, p.reset,
	)

	upMaxUnits := upRows * 8
	downMaxUnits := downRows * 3
	upUnits := make([]int, len(buckets))
	commUnits := make([]int, len(buckets))
	downUnits := make([]int, len(buckets))

	for i, b := range buckets {
		if b.Added > 0 && maxAdded > 0 {
			u := int(math.Round(math.Sqrt(float64(b.Added)/float64(maxAdded)) * float64(upMaxUnits)))
			if u < 1 {
				u = 1
			}
			if u > upMaxUnits {
				u = upMaxUnits
			}
			upUnits[i] = u
		}
		if b.Commits > 0 && maxCommits > 0 {
			u := int(math.Round(float64(b.Commits) / float64(maxCommits) * float64(upMaxUnits)))
			if u < 3 {
				u = 3 // ensure 1 commit is always clearly visible ('▃')
			}
			if u > upMaxUnits {
				u = upMaxUnits
			}
			commUnits[i] = u
		}
		if b.Removed > 0 && maxRemoved > 0 {
			u := int(math.Round(math.Sqrt(float64(b.Removed)/float64(maxRemoved)) * float64(downMaxUnits)))
			if u < 1 {
				u = 1
			}
			if u > downMaxUnits {
				u = downMaxUnits
			}
			downUnits[i] = u
		}
	}

	// 1. Upward rows: [green +added][cyan commits] side-by-side per bucket.
	for row := upRows - 1; row >= 0; row-- {
		label := ""
		sep := "│"
		if row == upRows-1 {
			label = "+" + formatCompactInt(maxAdded)
			sep = "┤"
		} else if row == 0 && upRows > 1 {
			label = "+"
		}
		var line strings.Builder
		fmt.Fprintf(&line, "%s%7s %s%s ", p.dim, label, sep, p.reset)
		for i := range buckets {
			if i > 0 {
				line.WriteByte(' ')
			}
			// Bar 1: +added (green)
			addCell := upUnits[i] - row*8
			if addCell <= 0 {
				line.WriteByte(' ')
			} else {
				if addCell > 8 {
					addCell = 8
				}
				line.WriteString(p.green)
				line.WriteRune(upwardBlocks[addCell])
				line.WriteString(p.reset)
			}
			// Bar 2: commits (cyan)
			commCell := commUnits[i] - row*8
			if commCell <= 0 {
				line.WriteByte(' ')
			} else {
				if commCell > 8 {
					commCell = 8
				}
				line.WriteString(p.cyan)
				line.WriteRune(upwardBlocks[commCell])
				line.WriteString(p.reset)
			}
		}
		if row == upRows-1 {
			fmt.Fprintf(&line, " %s├%s %s%s%s", p.dim, p.reset, p.cyan, formatCompactInt(maxCommits), p.reset)
		} else {
			fmt.Fprintf(&line, " %s│%s", p.dim, p.reset)
		}
		fmt.Fprintln(w, line.String())
	}

	// 2. Baseline axis row: 2-char "──" slot marker per bucket, closing right Y-axis at 0.
	{
		var line strings.Builder
		fmt.Fprintf(&line, "%s%7s ┼ ", p.dim, "0")
		for i := range buckets {
			if i > 0 {
				line.WriteByte(' ')
			}
			line.WriteString("──")
		}
		fmt.Fprintf(&line, " ┘ 0%s", p.reset)
		fmt.Fprintln(w, line.String())
	}

	// 3. Downward rows: [red -removed][space] per bucket.
	for row := 0; row < downRows; row++ {
		label := ""
		sep := "│"
		if row == downRows-1 {
			label = "-" + formatCompactInt(maxRemoved)
			sep = "┤"
		} else if row == 0 && downRows > 1 {
			label = "-"
		}
		var line strings.Builder
		fmt.Fprintf(&line, "%s%7s %s%s ", p.dim, label, sep, p.reset)
		for i, u := range downUnits {
			if i > 0 {
				line.WriteByte(' ')
			}
			remCell := u - row*3
			if remCell <= 0 {
				line.WriteByte(' ')
			} else {
				if remCell > 3 {
					remCell = 3
				}
				line.WriteString(p.red)
				line.WriteRune(downwardBlocks[remCell])
				line.WriteString(p.reset)
			}
			line.WriteByte(' ') // commits column has no downward bar
		}
		fmt.Fprintln(w, strings.TrimRight(line.String(), " "))
	}

	// 4. Date axis labels row.
	chartCols := len(buckets)*3 - 1
	fmt.Fprintf(w, "%s%10s%s%s\n", p.dim, "", buildDateTickLine(buckets, chartCols), p.reset)
}

func buildDateTickLine(buckets []TimeBucket, chartCols int) string {
	if len(buckets) == 0 || chartCols <= 0 {
		return ""
	}
	firstLbl := buckets[0].Start.Format("01-02")
	lastLbl := buckets[len(buckets)-1].End.Format("01-02")
	if chartCols < len(firstLbl)+len(lastLbl)+2 || firstLbl == lastLbl {
		return firstLbl
	}

	buf := []byte(strings.Repeat(" ", chartCols))
	copy(buf[0:], firstLbl)
	copy(buf[chartCols-len(lastLbl):], lastLbl)

	if chartCols >= 24 && len(buckets) >= 3 {
		midLbl := buckets[len(buckets)/2].Start.Format("01-02")
		midPos := (chartCols - len(midLbl)) / 2
		if midPos > len(firstLbl)+1 && midPos+len(midLbl)+1 < chartCols-len(lastLbl) {
			copy(buf[midPos:], midLbl)
		}
	}
	return strings.TrimRight(string(buf), " ")
}

func renderTopAuthors(w io.Writer, authors []AuthorSummary, totalCommits, limit, plotWidth int, p ansiPalette) {
	shown := authors
	if len(shown) > limit {
		shown = shown[:limit]
	}
	if len(shown) == 0 {
		return
	}

	if len(authors) > len(shown) {
		fmt.Fprintf(w, "\n%sTop Committers%s %s(top %d of %d)%s\n",
			p.bold, p.reset, p.dim, len(shown), len(authors), p.reset)
	} else {
		fmt.Fprintf(w, "\n%sTop Committers%s\n", p.bold, p.reset)
	}

	// Keep the entire row compact within detected / fallback width.
	barWidth := plotWidth / 3
	if barWidth < 8 {
		barWidth = 8
	}
	if barWidth > 18 {
		barWidth = 18
	}
	nameWidth := plotWidth / 2
	if nameWidth < 14 {
		nameWidth = 14
	}
	if nameWidth > 20 {
		nameWidth = 20
	}

	maxAuthorCommits := shown[0].Commits
	for _, a := range shown {
		displayName := a.Name
		if displayName == "" {
			displayName = a.Email
		}
		displayName = truncateSubject(displayName, nameWidth)
		bar := renderBar(a.Commits, maxAuthorCommits, barWidth)
		tone := barTone(a.Commits, maxAuthorCommits, p)
		pct := 0.0
		if totalCommits > 0 {
			pct = 100.0 * float64(a.Commits) / float64(totalCommits)
		}
		fmt.Fprintf(w, "  %-*s  %s%-*s%s  %3d %s(%2.0f%%)%s  %s+%s%s %s/%s %s-%s%s\n",
			nameWidth, displayName,
			tone, barWidth, bar, p.reset,
			a.Commits, p.dim, pct, p.reset,
			p.green, formatCompactInt(a.Added), p.reset,
			p.dim, p.reset,
			p.red, formatCompactInt(a.Removed), p.reset,
		)
	}
}

var fractionalBlocks = [8]rune{' ', '▏', '▎', '▍', '▌', '▋', '▊', '▉'}

// renderBar builds a smooth horizontal Unicode block bar scaled to maxWidth columns.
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

func formatCompactInt(n int) string {
	if n < 0 {
		return "-" + formatCompactInt(-n)
	}
	if n < 1000 {
		return fmt.Sprintf("%d", n)
	}
	if n < 10000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000.0)
	}
	if n < 1000000 {
		return fmt.Sprintf("%dk", int(math.Round(float64(n)/1000.0)))
	}
	return fmt.Sprintf("%.1fM", float64(n)/1000000.0)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
