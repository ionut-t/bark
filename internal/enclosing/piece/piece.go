// Package piece holds the types the related-code packages share: a
// repository version (Repo) and a range of lines shown to the model (Piece).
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

// Piece is a range of lines from one file, 1-based and inclusive.
type Piece struct {
	Path       string
	Start, End int
	// Label says why the piece is shown, e.g. "definition of Write".
	Label string
	Lines []string
}
