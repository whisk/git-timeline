package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// GitRepo wraps git commands executed against a specific repository path.
type GitRepo struct {
	Root   string
	GitDir string
}

// OpenGitRepo resolves the git repository containing dir.
func OpenGitRepo(dir string) (*GitRepo, error) {
	root, err := runGit(dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("not a git repository (%s): %w", dir, err)
	}
	root = strings.TrimSpace(root)

	gitDir, err := runGit(root, nil, "rev-parse", "--git-dir")
	if err != nil {
		return nil, fmt.Errorf("resolve git-dir: %w", err)
	}
	gitDir = strings.TrimSpace(gitDir)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(root, gitDir)
	}
	return &GitRepo{Root: root, GitDir: gitDir}, nil
}

func (r *GitRepo) git(stdin []byte, args ...string) (string, error) {
	return runGit(r.Root, stdin, args...)
}

func runGit(dir string, stdin []byte, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}

func runGitBytes(dir string, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.Bytes(), nil
}

// CurrentBranch returns the symbolic ref (e.g. "refs/heads/master"), short name ("master"),
// and whether HEAD is detached.
func (r *GitRepo) CurrentBranch() (fullRef string, shortName string, detached bool, err error) {
	out, err := r.git(nil, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		// Detached HEAD (exit code 1) or unborn; verify HEAD exists.
		if _, herr := r.git(nil, "rev-parse", "--verify", "HEAD"); herr != nil {
			return "", "", false, fmt.Errorf("repository has no commits yet")
		}
		return "", "HEAD", true, nil
	}
	fullRef = strings.TrimSpace(out)
	shortName = strings.TrimPrefix(fullRef, "refs/heads/")
	return fullRef, shortName, false, nil
}

// HeadHash returns the full SHA of HEAD.
func (r *GitRepo) HeadHash() (string, error) {
	out, err := r.git(nil, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// UserEmail returns git config user.email (empty if unset).
func (r *GitRepo) UserEmail() string {
	out, err := r.git(nil, "config", "user.email")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// CheckInProgressOperation returns an error if a merge, rebase, cherry-pick, revert, or bisect is active.
func (r *GitRepo) CheckInProgressOperation() error {
	markers := []struct {
		path string
		desc string
	}{
		{"MERGE_HEAD", "merge"},
		{"REBASE_HEAD", "rebase"},
		{"rebase-merge", "rebase"},
		{"rebase-apply", "rebase/am"},
		{"CHERRY_PICK_HEAD", "cherry-pick"},
		{"REVERT_HEAD", "revert"},
		{"BISECT_LOG", "bisect"},
	}
	for _, m := range markers {
		if _, err := os.Stat(filepath.Join(r.GitDir, m.path)); err == nil {
			return fmt.Errorf("a git %s is currently in progress; finish or abort it before rewriting history", m.desc)
		}
	}
	return nil
}

// LoadCommits loads commits reachable from HEAD in topological order (oldest -> newest),
// including per-commit added/removed line counts via --numstat.
// If loadSince is non-zero, it passes a buffered --since to git log for performance while still
// capturing boundary commits cleanly.
func (r *GitRepo) LoadCommits(loadSince time.Time) ([]Commit, error) {
	// Each commit emits: \x00<9 fields separated by \x1f>\x00<optional numstat lines>
	// %H: hash, %P: parents, %an: author name, %ae: author email, %at: author unix,
	// %cn: committer name, %ce: committer email, %ct: committer unix, %s: subject
	const format = "%x00%H%x1f%P%x1f%an%x1f%ae%x1f%at%x1f%cn%x1f%ce%x1f%ct%x1f%s%x00"
	args := []string{"log", "--reverse", "--topo-order", "--numstat", "--format=" + format}
	if !loadSince.IsZero() {
		// Subtract 48h buffer to catch any out-of-order committer/author dates near the start boundary.
		bufSince := loadSince.Add(-48 * time.Hour)
		args = append(args, fmt.Sprintf("--since=%d", bufSince.Unix()))
	}
	args = append(args, "HEAD")

	raw, err := runGitBytes(r.Root, nil, args...)
	if err != nil {
		return nil, err
	}

	var commits []Commit
	segments := bytes.Split(raw, []byte{0})
	// segments[0] is empty prefix before the first \x00;
	// odd segments are commit headers, even segments are following numstat blocks.
	for idx := 1; idx < len(segments); idx += 2 {
		hdr := bytes.TrimLeft(segments[idx], "\r\n")
		if len(hdr) == 0 {
			continue
		}
		fields := strings.Split(string(hdr), "\x1f")
		if len(fields) < 9 {
			continue
		}
		at, err := strconv.ParseInt(fields[4], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse author timestamp for %s: %w", fields[0], err)
		}
		ct, err := strconv.ParseInt(fields[7], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse committer timestamp for %s: %w", fields[0], err)
		}
		var parents []string
		if p := strings.TrimSpace(fields[1]); p != "" {
			parents = strings.Fields(p)
		}
		var added, removed int
		if idx+1 < len(segments) {
			added, removed = parseNumstatBlock(segments[idx+1])
		}
		commits = append(commits, Commit{
			Hash:           fields[0],
			Parents:        parents,
			AuthorName:     fields[2],
			AuthorEmail:    fields[3],
			AuthorDate:     time.Unix(at, 0),
			CommitterName:  fields[5],
			CommitterEmail: fields[6],
			CommitterDate:  time.Unix(ct, 0),
			Subject:        fields[8],
			LinesAdded:     added,
			LinesRemoved:   removed,
		})
	}
	return commits, nil
}

func parseNumstatBlock(raw []byte) (addedTotal, removedTotal int) {
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) < 2 {
			continue
		}
		if parts[0] != "-" {
			if a, err := strconv.Atoi(parts[0]); err == nil && a > 0 {
				addedTotal += a
			}
		}
		if parts[1] != "-" {
			if d, err := strconv.Atoi(parts[1]); err == nil && d > 0 {
				removedTotal += d
			}
		}
	}
	return addedTotal, removedTotal
}

// RemoteRefsContaining returns remote tracking refs (refs/remotes/*) that already contain
// any of the given commit hashes.
func (r *GitRepo) RemoteRefsContaining(hashes []string) ([]string, error) {
	seen := make(map[string]bool)
	for _, h := range hashes {
		out, err := r.git(nil, "for-each-ref", "--contains", h, "--format=%(refname:short)", "refs/remotes/")
		if err != nil {
			// If no remotes or commit check errors, propagate error only if unexpected.
			return nil, err
		}
		for _, line := range strings.Split(out, "\n") {
			ref := strings.TrimSpace(line)
			if ref != "" {
				seen[ref] = true
			}
		}
	}
	var refs []string
	for ref := range seen {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	return refs, nil
}

// RewriteResult summarizes a completed history rewrite.
type RewriteResult struct {
	OldHead          string
	NewHead          string
	BackupRef        string
	RewrittenCommits int
	TimestampChanged int
	StrippedSigs     int
}

// ApplyPlan rewrites git commit objects for all commits in plan and their descendants up to HEAD,
// then atomically updates branchRef (with an optional backup ref).
func (r *GitRepo) ApplyPlan(plan SchedulePlan, branchRef, branchShort string, createBackup bool, now time.Time) (RewriteResult, error) {
	var res RewriteResult
	if len(plan.Changes) == 0 {
		return res, nil
	}

	oldHead, err := r.HeadHash()
	if err != nil {
		return res, fmt.Errorf("read HEAD: %w", err)
	}
	res.OldHead = oldHead

	// 1. Collect exact subgraph of commits that must be rewritten:
	//    every modified commit plus all of its descendants up to HEAD.
	targetSet := make(map[string]bool)
	for _, ch := range plan.Changes {
		h := ch.Commit.Hash
		if targetSet[h] {
			continue
		}
		targetSet[h] = true
		out, err := r.git(nil, "rev-list", "--ancestry-path", h+".."+oldHead)
		if err != nil {
			return res, fmt.Errorf("find descendants of %s: %w", shortHash(h), err)
		}
		for _, line := range strings.Split(out, "\n") {
			desc := strings.TrimSpace(line)
			if desc != "" {
				targetSet[desc] = true
			}
		}
	}

	// 2. Read raw commit objects for all commits in targetSet and sort topologically (parents first).
	rawByHash := make(map[string][]byte, len(targetSet))
	parentsByHash := make(map[string][]string, len(targetSet))
	for h := range targetSet {
		raw, err := runGitBytes(r.Root, nil, "cat-file", "commit", h)
		if err != nil {
			return res, fmt.Errorf("cat-file commit %s: %w", shortHash(h), err)
		}
		rawByHash[h] = raw
		parentsByHash[h] = extractParents(raw)
	}

	ordered, err := topoSortSubgraph(targetSet, parentsByHash)
	if err != nil {
		return res, err
	}

	// 3. Rewrite each commit in topological order, writing new commit objects into git's object db.
	oldToNew := make(map[string]string, len(ordered))
	for _, oldHash := range ordered {
		var newAuthor, newCommitter *time.Time
		if ch, ok := plan.ByHash[oldHash]; ok {
			if ch.Reason != ReasonCommitterAlign {
				na := ch.NewAuthorDate
				newAuthor = &na
			}
			nc := ch.NewCommitterDate
			newCommitter = &nc
			res.TimestampChanged++
		}

		rewritten, strippedSig, err := rewriteRawCommit(rawByHash[oldHash], oldToNew, newAuthor, newCommitter)
		if err != nil {
			return res, fmt.Errorf("rewrite commit %s: %w", shortHash(oldHash), err)
		}
		if strippedSig {
			res.StrippedSigs++
		}

		newHashOut, err := r.git(rewritten, "hash-object", "-t", "commit", "-w", "--stdin")
		if err != nil {
			return res, fmt.Errorf("hash-object for %s: %w", shortHash(oldHash), err)
		}
		oldToNew[oldHash] = strings.TrimSpace(newHashOut)
		res.RewrittenCommits++
	}

	newHead, ok := oldToNew[oldHead]
	if !ok || newHead == "" {
		return res, errors.New("internal error: HEAD was not mapped during rewrite")
	}
	res.NewHead = newHead

	// 4. Verify the root tree of newHead is byte-for-byte identical to oldHead.
	oldTree, err := r.git(nil, "rev-parse", oldHead+"^{tree}")
	if err != nil {
		return res, fmt.Errorf("verify old tree: %w", err)
	}
	newTree, err := r.git(nil, "rev-parse", newHead+"^{tree}")
	if err != nil {
		return res, fmt.Errorf("verify new tree: %w", err)
	}
	if strings.TrimSpace(oldTree) != strings.TrimSpace(newTree) {
		return res, fmt.Errorf("safety abort: rewritten HEAD tree (%s) differs from original (%s)",
			strings.TrimSpace(newTree), strings.TrimSpace(oldTree))
	}

	// 5. Save backup ref before moving the branch.
	if createBackup {
		safeBranch := strings.ReplaceAll(branchShort, "/", "-")
		backupRef := fmt.Sprintf("refs/original/timeline/%s-%s", safeBranch, now.Format("20060102-150405"))
		if _, err := r.git(nil, "update-ref", backupRef, oldHead); err != nil {
			return res, fmt.Errorf("create backup ref %s: %w", backupRef, err)
		}
		res.BackupRef = backupRef
	}

	// 6. Atomically update the branch ref (or HEAD if detached) with compare-and-swap.
	targetRef := branchRef
	if targetRef == "" {
		targetRef = "HEAD"
	}
	if _, err := r.git(nil, "update-ref", "-m", "git-timeline: normalize commit timestamps", targetRef, newHead, oldHead); err != nil {
		return res, fmt.Errorf("update ref %s: %w", targetRef, err)
	}

	return res, nil
}

// extractParents reads all "parent <sha>" lines from a raw git commit object.
func extractParents(raw []byte) []string {
	headerPart := raw
	if idx := bytes.Index(raw, []byte("\n\n")); idx >= 0 {
		headerPart = raw[:idx]
	}
	var parents []string
	for _, line := range bytes.Split(headerPart, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("parent ")) {
			parents = append(parents, string(bytes.TrimSpace(line[len("parent "):])))
		}
	}
	return parents
}

// topoSortSubgraph performs Kahn's algorithm on targetSet using parentsByHash, returning parents before children.
func topoSortSubgraph(targetSet map[string]bool, parentsByHash map[string][]string) ([]string, error) {
	inDeg := make(map[string]int, len(targetSet))
	children := make(map[string][]string, len(targetSet))

	for h := range targetSet {
		inDeg[h] = 0
	}
	for h := range targetSet {
		for _, p := range parentsByHash[h] {
			if targetSet[p] {
				inDeg[h]++
				children[p] = append(children[p], h)
			}
		}
	}

	var queue []string
	for h, deg := range inDeg {
		if deg == 0 {
			queue = append(queue, h)
		}
	}
	sort.Strings(queue)

	ordered := make([]string, 0, len(targetSet))
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		ordered = append(ordered, cur)

		next := children[cur]
		sort.Strings(next)
		for _, ch := range next {
			inDeg[ch]--
			if inDeg[ch] == 0 {
				queue = append(queue, ch)
			}
		}
	}

	if len(ordered) != len(targetSet) {
		return nil, fmt.Errorf("cycle detected in commit graph (%d/%d sorted)", len(ordered), len(targetSet))
	}
	return ordered, nil
}

// rewriteRawCommit updates parent SHAs and author/committer timestamps in a raw git commit object,
// stripping any gpgsig header (which becomes invalid when the commit changes) while preserving
// all other headers and the commit message byte-for-byte.
func rewriteRawCommit(raw []byte, oldToNew map[string]string, newAuthor, newCommitter *time.Time) ([]byte, bool, error) {
	sepIdx := bytes.Index(raw, []byte("\n\n"))
	var headerBytes, bodyBytes []byte
	hasBodySep := false
	if sepIdx >= 0 {
		headerBytes = raw[:sepIdx]
		bodyBytes = raw[sepIdx+2:]
		hasBodySep = true
	} else {
		headerBytes = raw
	}

	lines := bytes.Split(headerBytes, []byte("\n"))
	var outLines [][]byte
	strippedSig := false

	for i := 0; i < len(lines); i++ {
		line := lines[i]

		// Gather any continuation lines (multi-line headers start continuation lines with a single space).
		end := i
		for end+1 < len(lines) && len(lines[end+1]) > 0 && lines[end+1][0] == ' ' {
			end++
		}

		switch {
		case bytes.HasPrefix(line, []byte("gpgsig ")) || bytes.HasPrefix(line, []byte("gpgsig-sha256 ")):
			strippedSig = true
			i = end
			continue

		case bytes.HasPrefix(line, []byte("parent ")):
			oldP := string(bytes.TrimSpace(line[len("parent "):]))
			if newP, ok := oldToNew[oldP]; ok {
				outLines = append(outLines, []byte("parent "+newP))
			} else {
				outLines = append(outLines, line)
			}

		case bytes.HasPrefix(line, []byte("author ")) && newAuthor != nil:
			updated, err := replaceIdentTimestamp(line, *newAuthor)
			if err != nil {
				return nil, false, fmt.Errorf("author header: %w", err)
			}
			outLines = append(outLines, updated)

		case bytes.HasPrefix(line, []byte("committer ")) && newCommitter != nil:
			updated, err := replaceIdentTimestamp(line, *newCommitter)
			if err != nil {
				return nil, false, fmt.Errorf("committer header: %w", err)
			}
			outLines = append(outLines, updated)

		default:
			for j := i; j <= end; j++ {
				outLines = append(outLines, lines[j])
			}
		}
		i = end
	}

	var buf bytes.Buffer
	buf.Write(bytes.Join(outLines, []byte("\n")))
	if hasBodySep {
		buf.WriteString("\n\n")
		buf.Write(bodyBytes)
	}
	return buf.Bytes(), strippedSig, nil
}

// replaceIdentTimestamp replaces "<unix> <tz>" after the closing '>' in an author/committer line.
func replaceIdentTimestamp(line []byte, newTime time.Time) ([]byte, error) {
	gt := bytes.LastIndexByte(line, '>')
	if gt < 0 {
		return nil, fmt.Errorf("malformed ident header %q", string(line))
	}
	prefix := line[:gt+1]
	ts := fmt.Sprintf(" %d %s", newTime.Unix(), newTime.Format("-0700"))
	out := make([]byte, 0, len(prefix)+len(ts))
	out = append(out, prefix...)
	out = append(out, ts...)
	return out, nil
}
