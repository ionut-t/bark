package plain

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/ionut-t/bark/v2/internal/check"
	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/prreview"
)

// threadCode reads what an open thread's point was about and where that
// code is now.
type threadCode struct {
	// span says where lines start..end of path at commit, or the lines
	// that replaced them, are at the pull request's head, and whether any
	// of them changed.
	span func(commit, path string, start, end int) (int, int, bool, error)
	// file reads path at commit.
	file func(commit, path string) ([]byte, error)
	// startsAfter reports whether the diff under review starts at commit or
	// after it, so every line it adds is new since commit. It may still
	// miss changes made between commit and its start. Nil means it doesn't.
	startsAfter func(commit string) bool
}

// maxElsewhereThreads caps the threads whose code didn't change that a run
// checks: each adds to the prompt of the check, which runs for them even
// when the review has no findings.
const maxElsewhereThreads = 10

// changedThreads returns the open threads Bark's check should look at, and
// the same threads as the check takes them: those whose code changed
// between the commit each was posted on and the pull request's head, then
// those whose code didn't change, which a fix elsewhere may still have
// fixed (check.Thread.Elsewhere). These are only checked when the diff
// under review starts at or after the commit they were raised on, so what
// it adds is new since then; newest first, up to maxElsewhereThreads, and
// only their files are read. w names the ones left unchecked. Threads that
// can't be compared are left open, and w says why.
func changedThreads(w io.Writer, threads []prreview.Thread, code threadCode) ([]prreview.Thread, []check.Thread) {
	var kept []prreview.Thread
	var toCheck []check.Thread
	type candidate struct {
		thread     prreview.Thread
		start, end int
	}
	var elsewhere []candidate
	var uncovered []string

	// read reads each file at each commit once: threads often share one.
	type fileAt struct{ commit, path string }
	type content struct {
		b   []byte
		err error
	}

	files := map[fileAt]content{}
	read := func(commit, path string) ([]byte, error) {
		k := fileAt{commit, path}
		if c, ok := files[k]; ok {
			return c.b, c.err
		}
		b, err := code.file(commit, path)
		files[k] = content{b, err}
		return b, err
	}

	diffIsNew := func(commit string) bool {
		return code.startsAfter != nil && code.startsAfter(commit)
	}

	failed := 0
	var errs []error
	fail := func(err error) {
		failed++
		// Threads on the same file and commit fail the same way.
		if !slices.ContainsFunc(errs, func(e error) bool { return e.Error() == err.Error() }) {
			errs = append(errs, err)
		}
	}

	for _, t := range threads {
		p := t.Point
		start, end, changed, err := code.span(p.Commit, p.File, p.Line, max(p.EndLine, p.Line))
		if err != nil {
			fail(err)
			continue
		}

		if !changed {
			if diffIsNew(p.Commit) {
				elsewhere = append(elsewhere, candidate{t, start, end})
			} else {
				uncovered = append(uncovered, p.Title)
			}
			continue
		}

		before, err := read(p.Commit, p.File)
		if err != nil {
			fail(err)
			continue
		}

		kept = append(kept, t)
		toCheck = append(toCheck, check.Thread{
			ID:        t.ID,
			Point:     p,
			Line:      start,
			EndLine:   end,
			Before:    string(before),
			DiffIsNew: diffIsNew(p.Commit),
		})
	}

	// Comment ids grow, so the newest threads come first. Files are read
	// only for the threads picked.
	slices.SortStableFunc(elsewhere, func(a, b candidate) int { return cmp.Compare(b.thread.Comment, a.thread.Comment) })

	picked := 0
	for _, c := range elsewhere {
		p := c.thread.Point
		if picked == maxElsewhereThreads {
			_, _ = fmt.Fprintf(w, "bark: left unchecked: %q: its code didn't change, and only %d such threads are checked per run\n",
				p.Title, maxElsewhereThreads)
			continue
		}

		before, err := read(p.Commit, p.File)
		if err != nil {
			fail(err)
			continue
		}

		picked++
		kept = append(kept, c.thread)
		toCheck = append(toCheck, check.Thread{
			ID:        c.thread.ID,
			Point:     p,
			Line:      c.start,
			EndLine:   c.end,
			Before:    string(before),
			Elsewhere: true,
			DiffIsNew: true,
		})
	}

	for _, title := range uncovered {
		_, _ = fmt.Fprintf(w, "bark: left unchecked: %q: its code didn't change, and this run's diff doesn't start at or after the commit it was raised on\n", title)
	}

	if failed > 0 {
		_, _ = fmt.Fprintf(w, "bark: warning: couldn't compare %d open thread(s) with the code now, so they're left open: %v\n",
			failed, errors.Join(errs...))
	}

	return kept, toCheck
}

// threadCodeAt reads the code of open threads with git, comparing it with
// head, which must be in the local repository like the commits the threads
// were posted on. since is the commit the diff under review starts at, or
// "" when it is the whole pull request: lines it adds may then have been
// there before a thread was raised, so it starts after no thread.
func threadCodeAt(maps *lineMaps, since string) threadCode {
	return threadCode{
		span: func(commit, path string, start, end int) (int, int, bool, error) {
			m, err := maps.get(commit, path)
			if err != nil {
				return 0, 0, false, err
			}
			if s, e, ok := m.Map(start, end); ok {
				return s, e, false, nil
			}
			s, e := m.Span(start, end)
			return s, e, true, nil
		},
		file: func(commit, path string) ([]byte, error) {
			ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
			defer cancel()
			return git.GetFileContent(ctx, commit, path)
		},
		startsAfter: func(commit string) bool {
			if since == "" {
				return false
			}
			ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
			defer cancel()
			return git.IsAncestor(ctx, commit, since)
		},
	}
}

// fixedThreads returns the threads the check found fixed (by index, with
// its reason), in order.
func fixedThreads(threads []prreview.Thread, fixed map[int]string) []prreview.Fixed {
	var out []prreview.Fixed
	for i, t := range threads {
		if reason, ok := fixed[i]; ok {
			out = append(out, prreview.Fixed{Thread: t, Reason: reason})
		}
	}
	return out
}

// resolveFixed replies on and resolves the threads the check found fixed
// as of head, says on w how it went, and returns the ones it resolved.
func resolveFixed(w io.Writer, fixed []prreview.Fixed, head string) []prreview.Thread {
	if len(fixed) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	resolved, err := prreview.Resolve(ctx, fixed, head)
	if len(resolved) > 0 {
		titles := make([]string, len(resolved))
		for i, t := range resolved {
			titles[i] = fmt.Sprintf("%q", t.Point.Title)
		}
		_, _ = fmt.Fprintf(w, "bark: resolved %d thread(s) Bark's check found fixed: %s\n", len(resolved), strings.Join(titles, ", "))
	}
	if err != nil {
		_, _ = fmt.Fprintf(w, "bark: warning: couldn't resolve %d fixed thread(s): %v\n", len(fixed)-len(resolved), err)
	}
	return resolved
}

// threadVerdicts is what the check found of the open threads it was given,
// by index (see check.Result).
type threadVerdicts struct {
	fixed map[int]string
	still map[int]check.Still
}

// stillThreads returns the threads the check found still there (by index),
// in order.
func stillThreads(threads []prreview.Thread, still map[int]check.Still) []prreview.Still {
	var out []prreview.Still
	for i, t := range threads {
		if s, ok := still[i]; ok {
			out = append(out, prreview.Still{Thread: t, Reason: s.Reason, Severity: s.Severity})
		}
	}
	return out
}

// stillApproval reports whether a review may approve the pull request when
// the check found the points of still still there, or why not: like a
// finding, one at or above threshold holds it back.
func stillApproval(still []prreview.Still, threshold findings.Severity) (bool, string) {
	blocking := 0
	for _, s := range still {
		severity := cmp.Or(s.Severity, s.Thread.Point.Severity)
		if threshold != "" && severity.AtLeast(threshold) {
			blocking++
		}
	}
	if blocking > 0 {
		return false, fmt.Sprintf("Bark's check found %d point(s) raised earlier, at or above %s severity, still there", blocking, threshold)
	}
	return true, ""
}

// replyStillThere replies on the open threads whose points the review in
// params repeats, or the check found still there, with something new to say
// (see prreview.Reply), and says on w how it went.
func replyStillThere(w io.Writer, params prreview.ReplyParams, maps *lineMaps) prreview.Replies {
	commits := prreview.ReplyCommits(params)
	if len(commits) == 0 || params.Scope.Head == "" {
		return prreview.Replies{Events: params.Events}
	}
	maps.fetchMissing(context.Background(), w, commits)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	replies, err := prreview.Reply(ctx, params, threadCodeAt(maps, "").span)
	if len(replies.Threads) > 0 {
		titles := make([]string, len(replies.Threads))
		for i, t := range replies.Threads {
			titles[i] = fmt.Sprintf("%q", t.Point.Title)
		}
		_, _ = fmt.Fprintf(w, "bark: replied on %d earlier thread(s) whose point is still there: %s\n", len(titles), strings.Join(titles, ", "))
	}
	if err != nil {
		_, _ = fmt.Fprintf(w, "bark: warning: couldn't reply on some earlier threads, so those findings stay in the review: %v\n", err)
	}

	return replies
}

// threadsToCheck returns the open threads of hist for Bark's check to say
// which are fixed (see changedThreads), or none when it can't: the threads
// couldn't be read, the check is off, or the pull request's head is
// unknown. It says why on w when that matters. since is the commit the
// diff under review starts at (git.ReviewDiff.Since).
func threadsToCheck(w io.Writer, hist prreview.History, checking bool, head, since string, maps *lineMaps) ([]prreview.Thread, []check.Thread) {
	if hist.ThreadsErr != nil {
		_, _ = fmt.Fprintf(w, "bark: warning: %v; fixed threads won't be resolved\n", hist.ThreadsErr)
		return nil, nil
	}
	if len(hist.Threads) == 0 {
		return nil, nil
	}
	if !checking {
		_, _ = fmt.Fprintln(w, "bark: fixed threads aren't resolved without Bark's check (--check)")
		return nil, nil
	}
	if head == "" {
		return nil, nil
	}

	maps.fetchMissing(context.Background(), w, threadCommits(hist.Threads))

	return changedThreads(w, hist.Threads, threadCodeAt(maps, since))
}

// threadCommits returns the commits threads were posted on, newest first
// (higher comment ID first, breaking ties by reverse slice order).
func threadCommits(threads []prreview.Thread) []string {
	order := make([]int, len(threads))
	for i := range order {
		order[i] = i
	}

	slices.SortFunc(order, func(a, b int) int {
		if c := cmp.Compare(threads[b].Comment, threads[a].Comment); c != 0 {
			return c
		}

		return cmp.Compare(b, a)
	})

	commits := make([]string, len(order))
	for i, idx := range order {
		commits[i] = threads[idx].Point.Commit
	}

	return commits
}

// lineMaps maps lines from the commits of earlier reviews to head with
// git, reading each file's changes once. Missing commits (for example,
// after a rebase or force-push) are fetched from origin up front, at most
// once per commit.
type lineMaps struct {
	head         string
	lookups      map[string]lineLookup
	fetched      map[string]error
	stopErr      error
	fetch        func(context.Context, string) error
	fetchTimeout time.Duration
	totalTimeout time.Duration
}

type lineLookup struct {
	m   git.LineMap
	err error
}

func newLineMaps(head string) *lineMaps {
	return &lineMaps{
		head:         head,
		lookups:      map[string]lineLookup{},
		fetched:      map[string]error{},
		fetch:        git.FetchCommit,
		fetchTimeout: gitTimeout,
		totalTimeout: 2 * gitTimeout,
	}
}

// fetchMissing fetches each commit in commits that isn't local from origin,
// newest first, at most once per commit in this run. It does nothing when
// head isn't local, no valid commit is missing, or an earlier fetch already
// hit an unrecoverable remote failure (such as ErrNoOrigin or a timeout).
// w receives a progress line before fetching begins.
func (l *lineMaps) fetchMissing(ctx context.Context, w io.Writer, commits []string) {
	if l.head == "" || len(commits) == 0 || l.stopErr != nil {
		return
	}

	var candidates []string
	seen := map[string]bool{}
	for _, c := range commits {
		if c == l.head || !git.IsCommitSHA(c) || seen[c] {
			continue
		}
		seen[c] = true
		if _, tried := l.fetched[c]; tried {
			continue
		}
		candidates = append(candidates, c)
	}
	if len(candidates) == 0 {
		return
	}

	checkCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	// Only fetch when head is local (without head, GetLineMap would still fail).
	if !git.HasCommit(checkCtx, l.head) {
		return
	}

	var missing []string
	for _, c := range candidates {
		if !git.HasCommit(checkCtx, c) {
			if checkCtx.Err() != nil {
				l.stopErr = checkCtx.Err()
				return
			}

			missing = append(missing, c)
		}
	}
	if len(missing) == 0 {
		return
	}

	if w != nil {
		_, _ = fmt.Fprintf(w, "bark: fetching %d missing commit(s) from origin\n", len(missing))
	}

	totalCtx, totalCancel := context.WithTimeout(ctx, l.totalTimeout)
	defer totalCancel()

	fetchedAny := false
	for _, c := range missing {
		if err := totalCtx.Err(); err != nil {
			l.stopErr = err
			break
		}

		// Fetching a newer commit may have brought this commit in as an ancestor.
		if fetchedAny {
			checkCtx, checkCancel := context.WithTimeout(totalCtx, gitTimeout)
			local := git.HasCommit(checkCtx, c)
			checkCancel()
			if local {
				l.fetched[c] = nil
				continue
			}

			if err := totalCtx.Err(); err != nil {
				l.stopErr = err
				break
			}
		}

		fetchCtx, fetchCancel := context.WithTimeout(totalCtx, l.fetchTimeout)
		err := l.fetch(fetchCtx, c)
		ctxErr := fetchCtx.Err()
		fetchCancel()

		l.fetched[c] = err
		if err == nil {
			fetchedAny = true
			continue
		}

		switch {
		case errors.Is(err, git.ErrNoOrigin):
			l.stopErr = git.ErrNoOrigin
		case ctxErr != nil:
			l.stopErr = ctxErr
		case errors.Is(err, context.DeadlineExceeded):
			l.stopErr = context.DeadlineExceeded
		}
		if l.stopErr != nil {
			break
		}
	}

	if fetchedAny {
		// A later fetch (for example, from dismissed findings) may have brought
		// in missing ancestors whose earlier lookups failed.
		for k, lk := range l.lookups {
			if errors.Is(lk.err, git.ErrCommitMissing) {
				delete(l.lookups, k)
			}
		}
	}
}

// get returns the line map of path from commit to head. Failures are kept
// too, so each (commit, path) is looked up once. If fetchMissing failed for
// commit (or stopped early on a remote error), its error is included alongside
// ErrCommitMissing.
func (l *lineMaps) get(commit, path string) (git.LineMap, error) {
	key := commit + "\x00" + path
	if lk, done := l.lookups[key]; done {
		return lk.m, lk.err
	}

	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()

	m, err := git.GetLineMap(ctx, commit, l.head, path)
	if errors.Is(err, git.ErrCommitMissing) {
		fetchErr, tried := l.fetched[commit]
		if !tried && git.IsCommitSHA(commit) {
			fetchErr = l.stopErr
		}
		if fetchErr != nil {
			reason := strings.Join(strings.Fields(fetchErr.Error()), " ")
			err = fmt.Errorf("%w (%s)", err, reason)
		}
	}

	l.lookups[key] = lineLookup{m, err}
	return m, err
}

// maxOpenReason caps the reason printed for a thread left open.
const maxOpenReason = 300

// threadSummary says on w how many of threads res found fixed, and why
// each other one stays open, in order.
func threadSummary(w io.Writer, threads []check.Thread, res check.Result) {
	_, _ = fmt.Fprintf(w, "bark: the check found %d of %d open thread(s) fixed\n", len(res.Fixed), len(threads))
	for i, t := range threads {
		why, ok := res.Open[i]
		if !ok {
			continue
		}
		why = strings.Join(strings.Fields(why), " ")
		if len(why) > maxOpenReason {
			why = strings.ToValidUTF8(why[:maxOpenReason], "") + "…"
		}
		_, _ = fmt.Fprintf(w, "bark: left open: %q: %s\n", t.Point.Title, why)
	}
}

// maxUnreadableLine caps a line of the check's answer shown on stderr, and
// maxUnreadableLines how many are shown.
const (
	maxUnreadableLine  = 300
	maxUnreadableLines = 3
)

// unreadableSummary shows on w the lines of the check's answer Bark
// couldn't read as JSON, cut short, so a CI log says what went wrong
// without BARK_DEBUG.
func unreadableSummary(w io.Writer, lines []string) {
	for _, l := range lines[:min(len(lines), maxUnreadableLines)] {
		if len(l) > maxUnreadableLine {
			l = strings.ToValidUTF8(l[:maxUnreadableLine], "") + "…"
		}
		_, _ = fmt.Fprintf(w, "bark: the check's answer had a line Bark couldn't read as JSON: %s\n", l)
	}
	switch extra := len(lines) - maxUnreadableLines; {
	case extra == 1:
		_, _ = fmt.Fprintln(w, "bark: and 1 more line it couldn't read")
	case extra > 1:
		_, _ = fmt.Fprintf(w, "bark: and %d more lines it couldn't read\n", extra)
	}
}
