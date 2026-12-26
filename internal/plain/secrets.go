package plain

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/redact"
)

// secretFindings returns Bark's own finding for each secret diff adds (see
// redact.Findings), marked if it repeats points in prior, those raised before
// on the pull request (see markRepeat). fileAt reads a file at the commit a
// point was raised on, to tell which secrets it was about. w gets a warning
// when that fails and the finding counts as new.
func secretFindings(w io.Writer, diff string, prior []findings.Finding, fileAt func(commit, path string) ([]byte, error)) []findings.Event {
	events := redact.Findings(diff)
	earlier := earlierSecrets{
		fileAt: fileAt,
		files:  map[string]earlierFile{},
	}
	for _, e := range events {
		markRepeat(w, e.Finding, prior, earlier)
	}
	return events
}

// markRepeat marks finding f dismissed if dismissed points in prior with its
// file and title cover its secrets (every one, if its line holds several).
// Otherwise it marks f raised before if a single undismissed point covers
// them all. An undismissed point that Bark resolved as fixed (the secret is
// back, so f is new) or its check doubted (it wasn't posted) doesn't count.
// Neither does one whose secrets Bark can't tell: posting f again costs one
// duplicate, as Bark can read the commit that one is posted on.
func markRepeat(w io.Writer, f *findings.Finding, prior []findings.Finding, earlier earlierSecrets) {
	var dismissed []string
	var raisedBy, dismissedBy, unknown *findings.Finding
	var unknownErr error

	for _, p := range prior {
		if p.File != f.File || !strings.EqualFold(strings.TrimSpace(p.Title), f.Title) {
			continue
		}
		if p.Dismissed == "" && (p.Fixed || p.Doubt != "") {
			continue
		}

		ids, err := earlier.ids(p)
		switch {
		case err != nil:
			unknown, unknownErr = &p, err
		case p.Dismissed == "":
			if containsAll(ids, f.SecretIDs) {
				raisedBy = &p
			}
		case slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(f.SecretIDs, id) }):
			dismissed = append(dismissed, ids...)
			if dismissedBy == nil {
				dismissedBy = &p
			}
		}
	}

	switch {
	case dismissedBy != nil && containsAll(dismissed, f.SecretIDs):
		f.Dismissed = pointName(*dismissedBy)
	case raisedBy != nil:
		f.RaisedBefore, f.Repeats = pointName(*raisedBy), raisedBy
	case unknown != nil:
		_, _ = fmt.Fprintf(w, "bark: warning: couldn't tell whether the secret at %s:%d is the one raised before at line %d, so it counts as new: %v\n",
			f.File, f.Line, unknown.Line, unknownErr)
	}
}

func containsAll(ids, want []string) bool {
	return !slices.ContainsFunc(want, func(id string) bool { return !slices.Contains(ids, id) })
}

// pointName names a point raised before, with where it was.
func pointName(p findings.Finding) string {
	if p.Line > 0 {
		return fmt.Sprintf("%s (`%s:%d`)", p.Title, p.File, p.Line)
	}
	return fmt.Sprintf("%s (`%s`)", p.Title, p.File)
}

// earlierSecrets tells which secrets points raised before were about,
// reading each file at each commit once.
type earlierSecrets struct {
	fileAt func(commit, path string) ([]byte, error)
	files  map[string]earlierFile
}

type earlierFile struct {
	events []findings.Event
	err    error
}

// ids returns the IDs of the secrets on point p's line, of the kind its
// title names, at the commit it was raised on.
func (s earlierSecrets) ids(p findings.Finding) ([]string, error) {
	key := p.Commit + "\x00" + p.File
	file, ok := s.files[key]
	if !ok {
		content, err := s.fileAt(p.Commit, p.File)
		file = earlierFile{err: err}
		if err == nil {
			file.events = redact.FindingsInFile(p.File, string(content))
		}
		s.files[key] = file
	}
	if file.err != nil {
		return nil, file.err
	}

	for _, e := range file.events {
		if e.Finding.Line == p.Line && strings.EqualFold(strings.TrimSpace(p.Title), e.Finding.Title) {
			return e.Finding.SecretIDs, nil
		}
	}
	return nil, fmt.Errorf("found no such secret on line %d of the version it was raised on", p.Line)
}
