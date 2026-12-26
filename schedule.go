package main

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"time"
)

// Commit represents a git commit's metadata relevant for timeline analysis and normalization.
type Commit struct {
	Hash           string
	Parents        []string
	AuthorName     string
	AuthorEmail    string
	AuthorDate     time.Time
	CommitterName  string
	CommitterEmail string
	CommitterDate  time.Time
	Subject        string
	LinesAdded     int
	LinesRemoved   int

	// Eligibility flags set before analysis or scheduling.
	InRange       bool
	AuthorMatches bool
}

// DateExclusionSet matches calendar dates excluded from timestamp normalization.
type DateExclusionSet struct {
	Recurring map[string]bool // "MM-DD"
	Exact     map[string]bool // "YYYY-MM-DD"
}

// ParseExcludedDates parses a list of "MM-DD" or "YYYY-MM-DD" strings into a DateExclusionSet.
func ParseExcludedDates(entries []string) (DateExclusionSet, error) {
	ds := DateExclusionSet{
		Recurring: make(map[string]bool),
		Exact:     make(map[string]bool),
	}
	for _, raw := range entries {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if len(s) == 5 && s[2] == '-' {
			if _, err := time.Parse("01-02", s); err != nil {
				return ds, fmt.Errorf("invalid excluded date MM-DD %q: %w", s, err)
			}
			ds.Recurring[s] = true
			continue
		}
		if len(s) == 10 && s[4] == '-' && s[7] == '-' {
			if _, err := time.Parse("2006-01-02", s); err != nil {
				return ds, fmt.Errorf("invalid excluded date YYYY-MM-DD %q: %w", s, err)
			}
			ds.Exact[s] = true
			continue
		}
		return ds, fmt.Errorf("invalid excluded date %q (expected MM-DD or YYYY-MM-DD)", s)
	}
	return ds, nil
}

// Contains reports whether local date t is in the exclusion set.
func (d DateExclusionSet) Contains(t time.Time) bool {
	if d.Recurring[t.Format("01-02")] {
		return true
	}
	return d.Exact[t.Format("2006-01-02")]
}

// ScheduleConfig controls window detection and off-window timestamp placement.
type ScheduleConfig struct {
	Location        *time.Location
	Now             time.Time // optional current wall-clock time; prevents future timestamps on today
	WindowStartHour int
	WindowStartMin  int
	WindowEndHour   int
	WindowEndMin    int
	ExcludedDates   DateExclusionSet
}

// DefaultScheduleConfig returns defaults: local timezone, 08:00-20:00 window, 12-25 & 01-01 excluded.
func DefaultScheduleConfig(loc *time.Location) ScheduleConfig {
	if loc == nil {
		loc = time.Local
	}
	ds, _ := ParseExcludedDates([]string{"12-25", "01-01"})
	return ScheduleConfig{
		Location:        loc,
		WindowStartHour: 8,
		WindowStartMin:  0,
		WindowEndHour:   20,
		WindowEndMin:    0,
		ExcludedDates:   ds,
	}
}

// StartOfISOWeek returns Monday 00:00:00 of the ISO week containing t (in t's location).
func StartOfISOWeek(t time.Time) time.Time {
	daysSinceMonday := (int(t.Weekday()) + 6) % 7
	return time.Date(t.Year(), t.Month(), t.Day()-daysSinceMonday, 0, 0, 0, 0, t.Location())
}

// StartOfWeeksWindow returns Monday 00:00:00 for a window covering `weeks` ISO weeks
// ending in t's week (weeks=1 -> current Monday 00:00, weeks=2 -> previous Monday 00:00).
func StartOfWeeksWindow(t time.Time, weeks int) time.Time {
	if weeks <= 1 {
		return StartOfISOWeek(t)
	}
	return StartOfISOWeek(t).AddDate(0, 0, -7*(weeks-1))
}

// IsActiveWeekday reports whether t (evaluated in cfg.Location) is Mon-Fri and not excluded.
func (cfg ScheduleConfig) IsActiveWeekday(t time.Time) bool {
	lt := t.In(cfg.Location)
	wd := lt.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	return !cfg.ExcludedDates.Contains(lt)
}

func (cfg ScheduleConfig) dayBounds(lt time.Time) (dayStart, winStart, winEnd, dayEnd time.Time) {
	y, m, d := lt.Date()
	loc := cfg.Location
	dayStart = time.Date(y, m, d, 0, 0, 0, 0, loc)
	winStart = time.Date(y, m, d, cfg.WindowStartHour, cfg.WindowStartMin, 0, 0, loc)
	winEnd = time.Date(y, m, d, cfg.WindowEndHour, cfg.WindowEndMin, 0, 0, loc)
	dayEnd = time.Date(y, m, d, 23, 59, 59, 0, loc)
	return dayStart, winStart, winEnd, dayEnd
}

// IsInWindow reports whether t falls within the configured quiet window [winStart, winEnd).
func (cfg ScheduleConfig) IsInWindow(t time.Time) bool {
	if !cfg.IsActiveWeekday(t) {
		return false
	}
	lt := t.In(cfg.Location)
	_, winStart, winEnd, _ := cfg.dayBounds(lt)
	return !lt.Before(winStart) && lt.Before(winEnd)
}

// ChangeReason categorizes why a commit's timestamp is being normalized.
type ChangeReason string

const (
	ReasonWindowShift    ChangeReason = "window-shift"
	ReasonSlotShift      ChangeReason = "slot-shift"
	ReasonCommitterAlign ChangeReason = "committer-align"
)

// PlannedChange records the planned timestamp update for a single commit.
type PlannedChange struct {
	Commit           Commit
	NewAuthorDate    time.Time
	NewCommitterDate time.Time
	Reason           ChangeReason
}

// SchedulePlan holds all planned timestamp changes and any warnings.
type SchedulePlan struct {
	Changes  []PlannedChange
	ByHash   map[string]PlannedChange
	Warnings []string
}

type commitClass int

const (
	classFixed commitClass = iota
	classMustMove
	classMovablePreWindow
	classMovablePostWindow
)

type dayItem struct {
	index  int // index into commits slice
	commit Commit
	class  commitClass
}

// PlanSchedule computes deterministic normalized timestamps for all commits in topological order (oldest -> newest).
func PlanSchedule(commits []Commit, cfg ScheduleConfig) SchedulePlan {
	plan := SchedulePlan{
		ByHash: make(map[string]PlannedChange),
	}
	if cfg.Location == nil {
		cfg.Location = time.Local
	}

	hasNow := !cfg.Now.IsZero()
	var nowLT time.Time
	var nowDay string
	if hasNow {
		nowLT = cfg.Now.In(cfg.Location).Truncate(time.Second)
		nowDay = nowLT.Format("2006-01-02")
	}

	// Precompute commit graph relationships and earliest immovable descendant CommitterDate.
	idxByHash := make(map[string]int, len(commits))
	for i, c := range commits {
		idxByHash[c.Hash] = i
	}
	children := make([][]int, len(commits))
	for i, c := range commits {
		for _, p := range c.Parents {
			if pIdx, ok := idxByHash[p]; ok {
				children[pIdx] = append(children[pIdx], i)
			}
		}
	}

	// If running on "today" before window-end, post-window evening hasn't started yet so today's
	// commits shift into today's pre-window morning [00:00, winStart-1s]. Any commit on today whose
	// immovable ancestor has CommitterDate > todayMorningEnd cannot shift earlier without inverting
	// parent -> child CommitterDate, so identify and skip those commits upfront with a warning.
	skippedToday := make([]bool, len(commits))
	if hasNow {
		todayDayStart, todayWinStart, todayWinEnd, _ := cfg.dayBounds(nowLT)
		if nowLT.Before(todayWinEnd) {
			morningEnd := todayWinStart.Add(-1 * time.Second)
			if nowLT.Before(morningEnd) {
				morningEnd = nowLT
			}
			noMorningRoom := !todayWinStart.After(todayDayStart)

			blockerHash := make([]string, len(commits))
			blockerTime := make([]time.Time, len(commits))
			for i, c := range commits {
				ltAuthor := c.AuthorDate.In(cfg.Location)
				ltComm := c.CommitterDate.In(cfg.Location)

				// Inherit blocker from any parent.
				for _, p := range c.Parents {
					if pIdx, ok := idxByHash[p]; ok && blockerHash[pIdx] != "" {
						if blockerHash[i] == "" || blockerTime[pIdx].After(blockerTime[i]) {
							blockerHash[i] = blockerHash[pIdx]
							blockerTime[i] = blockerTime[pIdx]
						}
					}
				}

				isEligible := c.InRange && c.AuthorMatches
				if !isEligible {
					if ltComm.After(morningEnd) {
						blockerHash[i] = c.Hash
						blockerTime[i] = ltComm
					}
					continue
				}

				onTodayAuthor := ltAuthor.Format("2006-01-02") == nowDay && cfg.IsInWindow(c.AuthorDate)
				onTodayCommOnly := !cfg.IsInWindow(c.AuthorDate) && ltComm.Format("2006-01-02") == nowDay && cfg.IsInWindow(c.CommitterDate)
				if onTodayAuthor || onTodayCommOnly {
					if noMorningRoom {
						skippedToday[i] = true
						blockerHash[i] = c.Hash
						blockerTime[i] = ltComm
						plan.Warnings = append(plan.Warnings, fmt.Sprintf(
							"%s: skipping commit %s: window starts at 00:00 and post-window %s has not started yet",
							nowDay, shortHash(c.Hash), todayWinEnd.Format("15:04"),
						))
					} else if blockerHash[i] != "" {
						skippedToday[i] = true
						plan.Warnings = append(plan.Warnings, fmt.Sprintf(
							"%s: skipping commit %s: ancestor %s is at %s and post-window %s has not started yet",
							nowDay, shortHash(c.Hash), shortHash(blockerHash[i]),
							blockerTime[i].Format("15:04:05"), todayWinEnd.Format("15:04"),
						))
					}
				}
			}
		}
	}

	isFixedCommit := func(idx int) bool {
		c := commits[idx]
		return !c.InRange || !c.AuthorMatches || skippedToday[idx]
	}

	minFixedDescComm := make([]time.Time, len(commits))
	minFixedDescHash := make([]string, len(commits))
	for i := len(commits) - 1; i >= 0; i-- {
		var best time.Time
		var bestHash string
		for _, chIdx := range children[i] {
			if isFixedCommit(chIdx) {
				cand := commits[chIdx].CommitterDate.In(cfg.Location)
				if best.IsZero() || cand.Before(best) {
					best = cand
					bestHash = commits[chIdx].Hash
				}
			}
			if !minFixedDescComm[chIdx].IsZero() {
				if best.IsZero() || minFixedDescComm[chIdx].Before(best) {
					best = minFixedDescComm[chIdx]
					bestHash = minFixedDescHash[chIdx]
				}
			}
		}
		minFixedDescComm[i] = best
		minFixedDescHash[i] = bestHash
	}

	// Group commits by local calendar day of AuthorDate, preserving topological order.
	type dayGroup struct {
		key   string
		items []dayItem
	}
	var days []dayGroup
	dayIdx := make(map[string]int)

	for i, c := range commits {
		lt := c.AuthorDate.In(cfg.Location)
		key := lt.Format("2006-01-02")
		idx, ok := dayIdx[key]
		if !ok {
			idx = len(days)
			dayIdx[key] = idx
			days = append(days, dayGroup{key: key})
		}

		cls := classFixed
		if !isFixedCommit(i) {
			if cfg.IsInWindow(c.AuthorDate) {
				cls = classMustMove
			} else if cfg.IsActiveWeekday(c.AuthorDate) {
				_, winStart, winEnd, _ := cfg.dayBounds(lt)
				if lt.Before(winStart) {
					cls = classMovablePreWindow
				} else if !lt.Before(winEnd) {
					cls = classMovablePostWindow
				}
			}
		}
		days[idx].items = append(days[idx].items, dayItem{
			index:  i,
			commit: c,
			class:  cls,
		})
	}

	for _, dg := range days {
		firstMust := -1
		lastMust := -1
		for i, it := range dg.items {
			if it.class == classMustMove {
				if firstMust == -1 {
					firstMust = i
				}
				lastMust = i
			}
		}
		if firstMust == -1 {
			continue
		}

		sampleLT := dg.items[firstMust].commit.AuthorDate.In(cfg.Location)
		dayStart, winStart, winEnd, dayEnd := cfg.dayBounds(sampleLT)

		useMorning := hasNow && dg.key == nowDay && nowLT.Before(winEnd)
		if hasNow && dg.key == nowDay && !nowLT.Before(winEnd) && nowLT.Before(dayEnd) {
			dayEnd = nowLT
		}

		var batch []dayItem
		var targetLo, targetHi time.Time
		preserveLowerBound := false

		if useMorning {
			// Shift today's in-window commits earlier across [00:00:00, min(winStart-1s, nowLT)].
			targetLo = dayStart
			targetHi = winStart.Add(-1 * time.Second)
			if nowLT.Before(targetHi) {
				targetHi = nowLT
			}

			// Inspect pre-window commits (< winStart) sitting before firstMust.
			var preMovable []dayItem
			for i := 0; i < firstMust; i++ {
				it := dg.items[i]
				lt := it.commit.AuthorDate.In(cfg.Location)
				if !lt.Before(winStart) {
					continue
				}
				if it.class == classFixed {
					candLo := lt.Add(1 * time.Second)
					if candLo.After(targetLo) {
						targetLo = candLo
					}
					preMovable = nil // earlier movable commits sit before this fixed barrier
				} else if it.class == classMovablePreWindow {
					preMovable = append(preMovable, it)
				}
			}

			// Collect window commits from firstMust..lastMust.
			var windowItems []dayItem
			var fixedInMiddle int
			for i := firstMust; i <= lastMust; i++ {
				it := dg.items[i]
				if it.class == classFixed {
					fixedInMiddle++
					continue
				}
				if it.class == classMustMove || it.class == classMovablePreWindow {
					windowItems = append(windowItems, it)
				}
			}
			if fixedInMiddle > 0 {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf(
					"%s: %d non-eligible commit(s) sit between window commits; their timestamps will not be modified",
					dg.key, fixedInMiddle,
				))
			}

			// Keep existing pre-window morning commits untouched if they sit before where our first
			// window commit naturally maps (and leave >= 5m per commit); otherwise absorb them.
			if len(preMovable) > 0 {
				lastPreLT := preMovable[len(preMovable)-1].commit.AuthorDate.In(cfg.Location)
				firstWinOrig := windowItems[0].commit.AuthorDate.In(cfg.Location)
				winSpan := winEnd.Sub(winStart)
				if winSpan <= 0 {
					winSpan = 12 * time.Hour
				}
				natFirst := targetLo.Add(time.Duration(clamp01(float64(firstWinOrig.Sub(winStart))/float64(winSpan)) * float64(targetHi.Sub(targetLo))))
				minRoom := time.Duration(len(windowItems)) * 2 * time.Minute
				if lastPreLT.Add(minGapFloor).Before(natFirst) && targetHi.Sub(lastPreLT) >= minRoom {
					candLo := lastPreLT.Add(1 * time.Second)
					if candLo.After(targetLo) {
						targetLo = candLo
					}
				} else {
					batch = append(batch, preMovable...)
				}
			}
			batch = append(batch, windowItems...)

			// Check any out-of-order pre-window commits after lastMust.
			for i := lastMust + 1; i < len(dg.items); i++ {
				it := dg.items[i]
				lt := it.commit.AuthorDate.In(cfg.Location)
				if !lt.Before(winStart) {
					continue
				}
				if it.class == classFixed {
					candHi := lt.Add(-1 * time.Second)
					if candHi.Before(targetHi) {
						targetHi = candHi
					}
					break
				}
				batch = append(batch, it)
			}
			if targetLo.After(targetHi) {
				targetLo = targetHi
			}
		} else {
			// Standard post-window placement into [winEnd, hardEnd].
			preserveLowerBound = true
			targetLo = winEnd
			targetHi = dayEnd

			var fixedInMiddle int
			for i := firstMust; i <= lastMust; i++ {
				it := dg.items[i]
				if it.class == classFixed {
					fixedInMiddle++
					continue
				}
				if it.class == classMovablePreWindow {
					continue
				}
				batch = append(batch, it)
			}
			if fixedInMiddle > 0 {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf(
					"%s: %d non-eligible commit(s) sit between window commits; their timestamps will not be modified",
					dg.key, fixedInMiddle,
				))
			}

			leadIn := 5 * time.Minute
			for i := lastMust + 1; i < len(dg.items); i++ {
				it := dg.items[i]
				lt := it.commit.AuthorDate.In(cfg.Location)
				if lt.Before(winEnd) {
					continue
				}
				if it.class == classFixed {
					candHi := lt.Add(-1 * time.Second)
					if candHi.Before(winEnd) {
						plan.Warnings = append(plan.Warnings, fmt.Sprintf(
							"%s: non-eligible commit %s at %s leaves no room after %s",
							dg.key, shortHash(it.commit.Hash), lt.Format("15:04:05"), winEnd.Format("15:04"),
						))
						targetHi = winEnd
					} else if candHi.Before(targetHi) {
						targetHi = candHi
					}
					break
				}

				comfortNeed := winEnd.Add(leadIn + time.Duration(len(batch))*defaultComfortGap)
				if comfortNeed.After(dayEnd) {
					comfortNeed = dayEnd
				}
				if lt.Before(comfortNeed) {
					batch = append(batch, it)
					continue
				}

				candHi := lt.Add(-1 * time.Second)
				if candHi.Before(targetHi) {
					targetHi = candHi
				}
				break
			}
		}

		// Also respect any immovable descendant CommitterDate reachable from this batch.
		var earliestDesc time.Time
		var earliestDescHash string
		for _, it := range batch {
			b := minFixedDescComm[it.index]
			if !b.IsZero() && (earliestDesc.IsZero() || b.Before(earliestDesc)) {
				earliestDesc = b
				earliestDescHash = minFixedDescHash[it.index]
			}
		}
		if !earliestDesc.IsZero() && !earliestDesc.After(targetHi) {
			candHi := earliestDesc.Add(-1 * time.Second)
			if candHi.Before(targetLo) {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf(
					"%s: non-eligible descendant %s (committer %s) leaves no room after %s",
					dg.key, shortHash(earliestDescHash), earliestDesc.Format("2006-01-02 15:04:05"), targetLo.Format("15:04"),
				))
				if !earliestDesc.Before(dayStart) {
					targetHi = targetLo
				}
			} else {
				targetHi = candHi
			}
		}

		placed := placeBatch(batch, winStart, winEnd, targetLo, targetHi, preserveLowerBound, cfg.Location)

		for i, it := range batch {
			newTS := placed[i].In(cfg.Location)
			origAuthor := it.commit.AuthorDate.In(cfg.Location)
			origCommitter := it.commit.CommitterDate.In(cfg.Location)

			newComm := newTS
			if origCommitter.Format("2006-01-02") > origAuthor.Format("2006-01-02") {
				if cfg.IsInWindow(it.commit.CommitterDate) {
					newComm = normalizeCommitterOnOwnDate(it.commit.CommitterDate, it.commit.Hash, minFixedDescComm[it.index], cfg)
				} else if !origCommitter.Before(newTS) {
					newComm = origCommitter
				}
			}

			if newTS.Equal(origAuthor) && newComm.Equal(origCommitter) {
				continue
			}
			reason := ReasonWindowShift
			if it.class == classMovablePostWindow || it.class == classMovablePreWindow {
				reason = ReasonSlotShift
			}
			ch := PlannedChange{
				Commit:           it.commit,
				NewAuthorDate:    newTS,
				NewCommitterDate: newComm,
				Reason:           reason,
			}
			plan.ByHash[it.commit.Hash] = ch
		}
	}

	// Second pass: handle commits whose AuthorDate is already outside the window,
	// but whose CommitterDate falls inside it (e.g. after amend/rebase).
	for i, c := range commits {
		if isFixedCommit(i) {
			continue
		}
		if _, already := plan.ByHash[c.Hash]; already {
			continue
		}
		if cfg.IsInWindow(c.CommitterDate) {
			origAuthorLT := c.AuthorDate.In(cfg.Location)
			origCommLT := c.CommitterDate.In(cfg.Location)
			if cfg.IsInWindow(origAuthorLT) {
				continue
			}
			var newComm time.Time
			if origCommLT.Format("2006-01-02") > origAuthorLT.Format("2006-01-02") {
				newComm = normalizeCommitterOnOwnDate(c.CommitterDate, c.Hash, minFixedDescComm[i], cfg)
			} else {
				newComm = origAuthorLT
			}
			ch := PlannedChange{
				Commit:           c,
				NewAuthorDate:    c.AuthorDate,
				NewCommitterDate: newComm,
				Reason:           ReasonCommitterAlign,
			}
			plan.ByHash[c.Hash] = ch
		}
	}

	// Third pass: enforce topological CommitterDate monotonicity (child >= max(parents))
	// across linear and merge chains whenever a commit or any of its ancestors is modified.
	effComm := make(map[string]time.Time, len(commits))
	subMod := make(map[string]bool, len(commits))
	for i, c := range commits {
		ec := c.CommitterDate.In(cfg.Location)
		mod := false
		if ch, ok := plan.ByHash[c.Hash]; ok {
			ec = ch.NewCommitterDate
			mod = true
		}
		var maxParentComm time.Time
		for _, p := range c.Parents {
			if subMod[p] {
				mod = true
			}
			if pc, ok := effComm[p]; ok {
				if maxParentComm.IsZero() || pc.After(maxParentComm) {
					maxParentComm = pc
				}
			}
		}

		if !isFixedCommit(i) && mod && !maxParentComm.IsZero() && ec.Before(maxParentComm) {
			offset := time.Duration(15+int(detUnit(c.Hash, "comm-bump")*45)) * time.Second
			cand := maxParentComm.Add(offset)
			if cfg.IsInWindow(cand) {
				_, wStart, wEnd, _ := cfg.dayBounds(cand.In(cfg.Location))
				if maxParentComm.Before(wStart) {
					cand = wStart.Add(-1 * time.Second)
					if cand.Before(maxParentComm) {
						cand = maxParentComm
					}
				} else {
					cand = wEnd.Add(offset)
				}
			}
			if hasNow && cand.After(nowLT) {
				if !nowLT.Before(maxParentComm) && !cfg.IsInWindow(nowLT) {
					cand = nowLT
				} else if !cfg.IsInWindow(maxParentComm) {
					cand = maxParentComm
				}
			}
			if bound := minFixedDescComm[i]; !bound.IsZero() {
				maxAllowed := bound.Add(-1 * time.Second)
				if cand.After(maxAllowed) {
					if !maxAllowed.Before(maxParentComm) && !cfg.IsInWindow(maxAllowed) {
						cand = maxAllowed
					} else if !cfg.IsInWindow(maxParentComm) {
						cand = maxParentComm
					}
				}
				if cand.After(bound) {
					plan.Warnings = append(plan.Warnings, fmt.Sprintf(
						"commit %s: non-eligible descendant %s (committer %s) precedes committer date %s",
						shortHash(c.Hash), shortHash(minFixedDescHash[i]),
						bound.Format("2006-01-02 15:04:05"), cand.Format("2006-01-02 15:04:05"),
					))
				}
			}

			if ch, ok := plan.ByHash[c.Hash]; ok {
				ch.NewCommitterDate = cand
				plan.ByHash[c.Hash] = ch
			} else if !cand.Equal(c.CommitterDate.In(cfg.Location)) {
				plan.ByHash[c.Hash] = PlannedChange{
					Commit:           c,
					NewAuthorDate:    c.AuthorDate,
					NewCommitterDate: cand,
					Reason:           ReasonCommitterAlign,
				}
			}
			ec = cand
		}

		effComm[c.Hash] = ec
		subMod[c.Hash] = mod
	}

	// Emit Changes in topological order (oldest -> newest).
	for _, c := range commits {
		if ch, ok := plan.ByHash[c.Hash]; ok {
			plan.Changes = append(plan.Changes, ch)
		}
	}

	return plan
}

// normalizeCommitterOnOwnDate normalizes an in-window CommitterDate onto off-window hours of its own calendar date.
func normalizeCommitterOnOwnDate(commDate time.Time, hash string, fixedBound time.Time, cfg ScheduleConfig) time.Time {
	lt := commDate.In(cfg.Location)
	dayStart, winStart, winEnd, dayEnd := cfg.dayBounds(lt)

	hasNow := !cfg.Now.IsZero()
	var nowLT time.Time
	if hasNow {
		nowLT = cfg.Now.In(cfg.Location).Truncate(time.Second)
	}
	isToday := hasNow && lt.Format("2006-01-02") == nowLT.Format("2006-01-02")

	var targetLo, targetHi time.Time
	if isToday && nowLT.Before(winEnd) {
		targetLo = dayStart
		targetHi = winStart.Add(-1 * time.Second)
		if nowLT.Before(targetHi) {
			targetHi = nowLT
		}
	} else {
		targetLo = winEnd
		targetHi = dayEnd
		if isToday && nowLT.Before(targetHi) {
			targetHi = nowLT
		}
	}

	if !fixedBound.IsZero() && !fixedBound.After(targetHi) {
		cand := fixedBound.Add(-1 * time.Second)
		if !cand.Before(targetLo) {
			targetHi = cand
		} else if !fixedBound.Before(dayStart) {
			targetHi = targetLo
		}
	}

	single := []dayItem{{
		commit: Commit{
			Hash:       hash + ":comm",
			AuthorDate: lt,
		},
		class: classMustMove,
	}}
	placed := placeBatch(single, winStart, winEnd, targetLo, targetHi, false, cfg.Location)
	return placed[0].In(cfg.Location)
}

const (
	defaultComfortGap = 12 * time.Minute
	minGapFloor       = 15 * time.Second
)

// placeBatch maps batch[0..N-1] linearly from [winStart, srcEnd] into [targetLo, targetHi]
// on the same calendar day, preserving relative commit bursts and pauses with a simple formula:
//
//	pos = slotStart + ((orig - srcStart) / srcSpan) * slotSpan + jitter
func placeBatch(
	batch []dayItem,
	winStart, winEnd, targetLo, targetHi time.Time,
	preserveLowerBound bool,
	loc *time.Location,
) []time.Time {
	n := len(batch)
	result := make([]time.Time, n)
	if n == 0 {
		return result
	}

	if targetHi.Before(targetLo) {
		targetHi = targetLo
	}
	avail := targetHi.Sub(targetLo)

	// Leave a small natural margin inside [targetLo, targetHi] when space permits.
	margin := minDuration(5*time.Minute, avail/12)
	slotStart := targetLo.Add(margin)
	slotEnd := targetHi.Add(-margin)
	if !slotEnd.After(slotStart) {
		slotStart = targetLo
		slotEnd = targetHi
	}
	slotSpan := slotEnd.Sub(slotStart)

	// Source span [srcStart, srcEnd]: [winStart, winEnd] normally, extended smoothly
	// if post-window commits (> winEnd) were absorbed into the batch.
	srcStart := winStart
	srcEnd := winEnd
	for _, it := range batch {
		orig := it.commit.AuthorDate.In(loc)
		if orig.After(srcEnd) {
			srcEnd = orig
		}
		if orig.Before(srcStart) {
			srcStart = orig
		}
	}
	if srcEnd.After(winEnd) && targetHi.After(srcEnd) {
		srcEnd = srcEnd.Add(targetHi.Sub(srcEnd) / 2)
	}
	srcSpan := srcEnd.Sub(srcStart)
	if srcSpan <= 0 {
		srcSpan = 12 * time.Hour
	}

	scale := 0.0
	if srcSpan > 0 {
		scale = float64(slotSpan) / float64(srcSpan)
	}

	lowerBounds := make([]time.Time, n)
	for i, it := range batch {
		orig := it.commit.AuthorDate.In(loc)
		if preserveLowerBound && it.class == classMovablePostWindow && orig.After(targetLo) {
			lowerBounds[i] = orig
		} else {
			lowerBounds[i] = targetLo
		}
	}

	raw := make([]time.Time, n)
	baseJitterCap := minDuration(3*time.Minute, slotSpan/12)
	for i, it := range batch {
		orig := it.commit.AuthorDate.In(loc)
		frac := clamp01(float64(orig.Sub(srcStart)) / float64(srcSpan))
		pos := slotStart.Add(time.Duration(frac * float64(slotSpan)))

		// Cap jitter proportionally to nearest neighbor gap so quick bursts stay tight.
		jitterMax := baseJitterCap
		if n > 1 && scale > 0 {
			nearestGap := srcSpan
			if i > 0 {
				if g := orig.Sub(batch[i-1].commit.AuthorDate.In(loc)); g >= 0 && g < nearestGap {
					nearestGap = g
				}
			}
			if i+1 < n {
				if g := batch[i+1].commit.AuthorDate.In(loc).Sub(orig); g >= 0 && g < nearestGap {
					nearestGap = g
				}
			}
			neighborCap := time.Duration(float64(nearestGap) * scale * 0.35)
			if neighborCap < jitterMax {
				jitterMax = neighborCap
			}
		}

		if jitterMax > 0 {
			jit := time.Duration((detUnit(it.commit.Hash, "jit")*2 - 1) * float64(jitterMax))
			pos = pos.Add(jit)
		}
		raw[i] = pos.Truncate(time.Second)
	}

	// Enforce minimum spacing (15s floor, compressed automatically if window is tight) and [targetLo, targetHi] bounds.
	totalSecs := int64(avail / time.Second)
	minGapSecs := int64(minGapFloor / time.Second)
	if n > 1 {
		maxEvenGap := totalSecs / int64(n-1)
		if maxEvenGap < 1 {
			minGapSecs = 0
		} else if maxEvenGap < minGapSecs*3 {
			minGapSecs = maxInt64(1, maxEvenGap/3)
		}
	}
	minGap := time.Duration(minGapSecs) * time.Second

	// Forward pass: enforce lowerBounds and strict monotonicity.
	for i := 0; i < n; i++ {
		t := raw[i]
		if t.Before(lowerBounds[i]) {
			t = lowerBounds[i]
		}
		if i > 0 {
			minAllowed := result[i-1].Add(minGap)
			if t.Before(minAllowed) {
				t = minAllowed
			}
		}
		result[i] = t
	}

	// Backward pass: if we overshot targetHi, compress backward while keeping >= targetLo.
	if result[n-1].After(targetHi) {
		result[n-1] = targetHi
		for i := n - 2; i >= 0; i-- {
			maxAllowed := result[i+1].Add(-minGap)
			if result[i].After(maxAllowed) {
				result[i] = maxAllowed
			}
		}
	}

	// Extreme crowding fallback: linear interpolation across [targetLo, targetHi].
	if result[0].Before(targetLo) {
		if n == 1 {
			result[0] = targetLo
		} else {
			for i := 0; i < n; i++ {
				sec := int64(math.Round(float64(i) * float64(totalSecs) / float64(n-1)))
				t := targetLo.Add(time.Duration(sec) * time.Second)
				if i > 0 && !t.After(result[i-1]) && result[i-1].Before(targetHi) {
					t = result[i-1].Add(time.Second)
				}
				if t.After(targetHi) {
					t = targetHi
				}
				result[i] = t
			}
		}
	}

	// Final clamp safeguard and natural non-:00 seconds where neighbor bounds permit.
	for i := range result {
		t := result[i].Truncate(time.Second).In(loc)
		if t.Before(targetLo) {
			t = targetLo
		}
		if t.After(targetHi) {
			t = targetHi
		}
		result[i] = t
	}
	for i := range result {
		lo := lowerBounds[i]
		if i > 0 {
			if p := result[i-1].Add(time.Second); p.After(lo) {
				lo = p
			}
		}
		hi := targetHi
		if i+1 < n {
			if nx := result[i+1].Add(-time.Second); nx.Before(hi) {
				hi = nx
			}
		}
		result[i] = addNaturalSeconds(result[i], batch[i].commit.Hash, lo, hi).In(loc)
	}

	return result
}

// addNaturalSeconds replaces exact :00 seconds with a deterministic 1..59 second offset when possible.
func addNaturalSeconds(t time.Time, hash string, lo, hi time.Time) time.Time {
	t = t.Truncate(time.Second)
	if t.Second() != 0 {
		return t
	}
	sec := 1 + int(detUnit(hash, "sec")*58)
	cand := t.Add(time.Duration(sec) * time.Second)
	if !cand.Before(lo) && !cand.After(hi) {
		return cand
	}
	return t
}

// detUnit returns a deterministic pseudo-random float64 in [0, 1) derived from hash and salt.
func detUnit(hash, salt string) float64 {
	sum := sha256.Sum256([]byte(hash + ":" + salt))
	v := binary.BigEndian.Uint64(sum[:8])
	return float64(v) / float64(^uint64(0))
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func shortHash(h string) string {
	if len(h) > 7 {
		return h[:7]
	}
	return h
}
