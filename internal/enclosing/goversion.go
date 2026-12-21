package enclosing

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/diffs"
	"github.com/ionut-t/bark/v2/internal/enclosing/golang"
	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/ionut-t/bark/v2/internal/git"
)

// maxGoModReads caps how many distinct directories GoVersionNote probes for
// go.mod in one review, bounding sequential GitHub API calls when a pull
// request's head commit isn't local.
const maxGoModReads = 32

const goVersionGuidance = "language features and standard library APIs, and those of earlier versions, exist: " +
	"don't report one as missing or nonexistent because you don't know it. " +
	"The go.mod version is the default; a file's //go:build go1.N line can change it for that file. " +
	"Rules from earlier Go versions may have been relaxed in the version a file targets: " +
	"don't report code as failing to compile or as invalid because of a rule remembered from an earlier version, unless it still holds in that version. " +
	"Don't comment on the Go version itself.\n\n"

// AddGoVersionNote appends the Go version note for r.Diff to r.Notes.
func AddGoVersionNote(ctx context.Context, r *git.ReviewDiff) {
	if r == nil || r.Diff == "" {
		return
	}

	maxReads := 0
	if r.NewSideIsRemote(ctx) {
		maxReads = maxGoModReads
	}

	r.Notes += GoVersionNote(ctx, *r, r.Diff, maxReads)
}

// GoVersionNote returns a "## Go version" markdown note naming the Go version
// of the go.mod nearest above each Go file changed by diff, or "" when no Go
// files changed or no go.mod with a go directive can be read. When maxReads is
// greater than 0, at most that many distinct directories are probed.
func GoVersionNote(ctx context.Context, repo piece.Repo, diff string, maxReads int) string {
	if repo == nil {
		return ""
	}

	dirs := changedGoDirs(diff)
	if len(dirs) == 0 {
		return ""
	}

	found := golang.NearestModules(ctx, dirs, repo.NewSideFile, maxReads, nil)
	seen := map[string]bool{}
	var mods []golang.GoMod
	for _, m := range found {
		if m.GoVersion == "" || seen[m.Dir] {
			continue
		}

		seen[m.Dir] = true
		mods = append(mods, m)
	}

	slices.SortFunc(mods, func(a, b golang.GoMod) int {
		return strings.Compare(a.Dir, b.Dir)
	})

	return formatGoVersionNote(mods)
}

// changedGoDirs returns the distinct, sorted repository-relative directories
// of non-deleted Go files changed or moved by diff.
func changedGoDirs(diff string) []string {
	seen := map[string]bool{}
	add := func(p string) {
		if hasControlChar(p) || !strings.HasSuffix(p, ".go") {
			return
		}

		p = path.Clean(p)
		if p == "." || p == ".." || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "../") {
			return
		}

		dir := path.Dir(p)
		if strings.ContainsRune(dir, '`') {
			return
		}

		seen[dir] = true
	}

	for p := range diffs.ChangedFiles(diff) {
		add(p)
	}
	for _, mv := range diffs.MovedFiles(diff) {
		add(mv.To)
	}

	if len(seen) == 0 {
		return nil
	}

	dirs := slices.Collect(maps.Keys(seen))
	slices.Sort(dirs)
	return dirs
}

func hasControlChar(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}

	return false
}

func formatGoVersionNote(mods []golang.GoMod) string {
	switch len(mods) {
	case 0:
		return ""
	case 1:
		m := mods[0]
		return fmt.Sprintf("## Go version\n\n"+
			"`%s` targets Go %s, a released version that may be newer than your training data. "+
			"Its "+goVersionGuidance, path.Join(m.Dir, "go.mod"), m.GoVersion)
	}

	var sb strings.Builder
	sb.WriteString("## Go version\n\n")
	sb.WriteString("These go.mod files target released Go versions that may be newer than your training data:\n\n")
	for _, m := range mods {
		fmt.Fprintf(&sb, "- `%s` targets Go %s\n", path.Join(m.Dir, "go.mod"), m.GoVersion)
	}
	sb.WriteString("\nEach Go file follows the nearest go.mod above it. Their ")
	sb.WriteString(goVersionGuidance)
	return sb.String()
}
