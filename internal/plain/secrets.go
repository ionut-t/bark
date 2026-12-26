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
// redact.Findings). prior are the points raised before on the pull
// request: a finding about the same secrets as one of them in its file is
// marked raised before, or dismissed if that point was dismissed. fileAt
// reads a file at the commit a point was raised on, to tell which secrets it
// was about. w gets a warning when a dismissal is lost because it can't.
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

// markRepeat marks finding f raised before, or dismissed, if points in prior
// with its file and title were about the same secrets: all of them, if its
// line holds several. Unless it was dismissed, a point Bark resolved as fixed
// isn't repeated (the secret is back, so f is new), nor is one Bark's check
// doubted, which wasn't posted. If Bark can't tell which secret a point was
// about, f counts as raised before, but never as dismissed.
func markRepeat(w io.Writer, f *findings.Finding, prior []findings.Finding, earlier earlierSecrets) {
	var raised, dismissed []string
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
		if err != nil {
			// A dismissed one is worth the warning: its dismissal is lost.
			if unknown == nil || p.Dismissed != "" || unknown.Dismissed == "" {
				unknown, unknownErr = &p, err
			}
			continue
		}
		if !slices.ContainsFunc(f.SecretIDs, func(id string) bool { return slices.Contains(ids, id) }) {
			continue
		}

		raised, raisedBy = append(raised, ids...), &p
		if p.Dismissed != "" {
			dismissed = append(dismissed, ids...)
			if dismissedBy == nil {
				dismissedBy = &p
			}
		}
	}

	switch {
	case dismissedBy != nil && containsAll(dismissed, f.SecretIDs):
		f.Dismissed = pointName(*dismissedBy)
	case raisedBy != nil && containsAll(raised, f.SecretIDs):
		f.RaisedBefore, f.Repeats = pointName(*raisedBy), raisedBy
	case unknown != nil:
		f.RaisedBefore, f.Repeats = pointName(*unknown), unknown
		if unknown.Dismissed != "" {
			_, _ = fmt.Fprintf(w, "bark: warning: couldn't tell whether the secret at %s:%d is the one dismissed at line %d, so it still counts: %v\n",
				f.File, f.Line, unknown.Line, unknownErr)
		}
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
