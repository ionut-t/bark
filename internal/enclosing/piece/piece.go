// Package piece holds the types the related-code packages share: a
// repository version (Repo) and an excerpt of a file shown to the model
// (Piece).
package piece

import "context"

// Repo is the version of a repository a review belongs to.
// git.ReviewDiff implements it.
type Repo interface {
	// NewSideFile reads a file as it is on the new side of the diff.
	NewSideFile(ctx context.Context, path string) ([]byte, error)
	// RepoFile reads a file the diff doesn't change.
	RepoFile(ctx context.Context, path string) ([]byte, error)
	// Grep returns the files that contain word as a whole word among the
	// files matching the glob patterns.
	Grep(ctx context.Context, word string, globs ...string) ([]string, error)
}

// Piece is an excerpt of one file. Start and End are its 1-based,
// inclusive bounds in the file. Lines is the text shown: in related code
// every line from Start to End, while a library piece may leave lines out
// (a doc comment, the lines between a class and its __init__, or the lines
// past a cap), so Lines[i] needn't be line Start+i.
type Piece struct {
	Path       string
	Start, End int
	// Label says why the piece is shown, e.g. "definition of Write".
	Label string
	Lines []string
}

// MaxPieceChars is the most bytes a piece may hold, newlines left
// out, and MaxLineChars the most one of its lines may: one line can
// hold a whole program, so lines alone don't cap a piece. A longer
// piece is left out.
const (
	MaxPieceChars = 8000
	MaxLineChars  = 1000
)

// TooLong reports whether a piece's lines are over MaxPieceChars bytes
// together, or one of them over MaxLineChars.
func TooLong(lines []string) bool {
	n := 0
	for _, l := range lines {
		if len(l) > MaxLineChars {
			return true
		}
		n += len(l)
	}

	return n > MaxPieceChars
}
