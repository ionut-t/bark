package golang

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// goVersionRe matches a Go language version as accepted by a go.mod go
// directive: 1.N, 1.N.P, or a pre-release (1.NalphaK, 1.NbetaK, 1.NrcK).
var goVersionRe = regexp.MustCompile(`^1\.[0-9]+(?:\.[0-9]+|(?:alpha|beta|rc)[0-9]+)?$`)

// GoMod is the parsed content of one go.mod file.
type GoMod struct {
	// Dir is the repository-relative directory holding go.mod ("." at root).
	Dir string
	// Path is the module path from the module directive, or "".
	Path string
	// GoVersion is the version from the go directive, or "".
	GoVersion string
	// Requires maps each required module path to its version.
	Requires map[string]string
	// Replaces maps "path" or "path version" to its replace target.
	Replaces map[string]string
}

// GoModToken returns a go.mod token as Go reads it: a quoted one ("…" or
// `…`) unquoted, escapes decoded, or "" when it doesn't decode.
func GoModToken(f string) string {
	if !strings.HasPrefix(f, `"`) && !strings.HasPrefix(f, "`") {
		return f
	}

	u, err := strconv.Unquote(f)
	if err != nil {
		return ""
	}

	return u
}

// ParseGoMod parses a go.mod file's module path, go directive, require
// entries and replace entries.
func ParseGoMod(src []byte) GoMod {
	var m GoMod
	block := ""

	for line := range strings.SplitSeq(string(src), "\n") {
		line, _, _ = strings.Cut(line, "//")
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
			continue
		case block != "" && f[0] == ")":
			block = ""
			continue
		case block == "" && len(f) == 2 && f[1] == "(":
			block = f[0]
			continue
		}

		kind := block
		if kind == "" {
			kind, f = f[0], f[1:]
		}

		for i := range f {
			f[i] = GoModToken(f[i])
		}

		switch {
		case kind == "module" && len(f) == 1 && m.Path == "":
			m.Path = f[0]
		case kind == "go" && len(f) == 1 && m.GoVersion == "":
			if goVersionRe.MatchString(f[0]) {
				m.GoVersion = f[0]
			}
		case kind == "require" && len(f) >= 2:
			if m.Requires == nil {
				m.Requires = map[string]string{}
			}
			m.Requires[f[0]] = f[1]
		case kind == "replace":
			if i := slices.Index(f, "=>"); i == 1 || i == 2 {
				if m.Replaces == nil {
					m.Replaces = map[string]string{}
				}
				m.Replaces[strings.Join(f[:i], " ")] = strings.Join(f[i+1:], " ")
			}
		}
	}

	return m
}

// NearestModules finds the go.mod nearest above each repository-relative
// directory in dirs, returning a map from each resolved directory to its
// parsed GoMod. Each directory is read at most once; callers that resolve
// directories over several calls can pass a non-nil cache to share lookups
// across calls (a nil cache allocates one for this call). It walks up to the
// parent directory only when read returns an error matching fs.ErrNotExist;
// any other error or reaching maxReads (when maxReads > 0) leaves that
// directory out of the returned map instead of guessing an outer module.
// Directories already in cache do not count toward maxReads.
func NearestModules(
	ctx context.Context,
	dirs []string,
	read func(ctx context.Context, path string) ([]byte, error),
	maxReads int,
	cache map[string]GoMod,
) map[string]GoMod {
	if cache == nil {
		cache = make(map[string]GoMod, len(dirs))
	}
	reads := 0

	var resolve func(dir string) (GoMod, bool)
	resolve = func(dir string) (GoMod, bool) {
		if m, ok := cache[dir]; ok {
			return m, false
		}

		if maxReads > 0 && reads >= maxReads {
			return GoMod{}, true
		}

		reads++
		src, err := read(ctx, path.Join(dir, "go.mod"))

		var m GoMod
		var capped bool
		switch {
		case err == nil:
			m = ParseGoMod(src)
			m.Dir = dir
		case errors.Is(err, fs.ErrNotExist) && dir != "." && dir != "/":
			m, capped = resolve(path.Dir(dir))
		}

		if !capped {
			cache[dir] = m
		}

		return m, capped
	}

	out := make(map[string]GoMod, len(dirs))
	for _, raw := range dirs {
		dir := path.Clean(raw)
		if dir == ".." || strings.HasPrefix(dir, "/") || strings.HasPrefix(dir, "../") {
			continue
		}

		if m, _ := resolve(dir); m.Dir != "" {
			out[dir] = m
		}
	}

	return out
}
