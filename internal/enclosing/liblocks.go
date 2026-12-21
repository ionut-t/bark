package enclosing

import (
	"encoding/json"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/manifest"
	"github.com/pelletier/go-toml/v2"
)

// Lockfiles: which versions of npm and Python packages the head of the
// change pins. Library code read from node_modules or a Python
// environment is shown only for a version the nearest lockfile pins: what
// is installed may be another commit's.

// npmLockfiles and pyLockfiles are the lockfiles looked for, in order, in
// each directory from a file's up to the repository's root. Python's
// requirements files come after them (see requirementsPinned).
var (
	npmLockfiles = []string{"npm-shrinkwrap.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock"}
	pyLockfiles  = []string{"uv.lock", "poetry.lock", "pdm.lock", "Pipfile.lock"}
)

// dependencyFiles are the files whose added lines name packages the change
// adds or re-pins: lockfiles and manifests, and requirements files (see
// isRequirements).
var dependencyFiles = set(append(append([]string{"package.json", "pyproject.toml", "Pipfile", "setup.cfg", "setup.py", "Cargo.toml", "Cargo.lock"}, npmLockfiles...), pyLockfiles...)...)

// isDependencyFile reports whether p is a lockfile, a manifest or a
// requirements file.
func isDependencyFile(p string) bool {
	return dependencyFiles[path.Base(p)] || isRequirements(p)
}

// isRequirements reports whether p is a pip requirements file:
// requirements.txt, requirements-dev.txt, dev-requirements.txt, or any
// .txt in a requirements directory.
func isRequirements(p string) bool {
	if path.Ext(p) != ".txt" {
		return false
	}
	return strings.Contains(path.Base(p), "requirements") || path.Base(path.Dir(p)) == "requirements"
}

// pinned reports whether the lockfile nearest above the file from pins
// name (an npm package, or a Python distribution when python) at version.
// No lockfile, or one that can't be read, pins nothing.
func (l *libraryLookup) pinned(from, name, version string, python bool) bool {
	vs := l.pinVersions(from, name, python)
	if python {
		return slices.Contains(vs, version)
	}
	// Semver build metadata (1.0.0+abc) isn't part of the version.
	return slices.ContainsFunc(vs, func(v string) bool { return manifest.NPMVersion(v) == manifest.NPMVersion(version) })
}

// npmPinned reports whether the npm lockfile nearest above from pins the
// package name, resolved from startDir to the repository-relative install
// path installRel, at version. fromPkg is "name@version" when resolving
// from another installed package (npmFromPackage), or "" from source code
// (npmInstalled).
//
// For path-keyed lockfiles (package-lock.json, npm-shrinkwrap.json,
// bun.lock) the entry resolved for startDir must match installRel and
// version. For pnpm-lock.yaml, source lookups match importers when
// present and package-to-package lookups match the importing package's
// snapshot/package dependency edge. Otherwise (yarn.lock, or a minimal
// pnpm lockfile without importers) only a uniquely pinned version passes
// — when several versions exist and the install path can't be told, the
// answer is unknown (false).
func (l *libraryLookup) npmPinned(from, startDir, installRel, fromPkg, name, version string) bool {
	matched := false
	l.nearestPins(from, false, []string{name}, func(lockPath string, ps manifest.Pins) bool {
		lockDir := path.Dir(lockPath)
		lp := l.lockPaths[lockPath]
		// Every resolved package must sit inside the lockfile's own
		// directory tree: an unrelated install above lockDir isn't
		// governed by this lockfile.
		if _, inLock := relUnder(lockDir, installRel); !inLock {
			return true
		}

		// pnpm package-to-package lookup (e.g. inside .pnpm virtual store):
		// verify the importing package's own dependency edge in snapshots /
		// packages rather than falling back to any global pin.
		if !lp.Exact && fromPkg != "" && len(lp.PkgDeps) > 0 {
			if deps, ok := lp.PkgDeps[fromPkg]; ok {
				if v, hasEdge := deps[name]; hasEdge && v != "" {
					matched = manifest.NPMVersion(v) == manifest.NPMVersion(version)
				}
			}
			return true
		}

		if lp.Exact || lp.HasImporters {
			if relStart, startInLock := relUnder(lockDir, startDir); startInLock {
				for d := relStart; ; d = path.Dir(d) {
					if path.Base(d) != "node_modules" {
						candKey := path.Join(d, "node_modules", name)
						if v, ok := lp.Paths[candKey]; ok {
							if v == "" {
								return true
							}
							expected := path.Join(lockDir, candKey)
							matched = installRel == expected && manifest.NPMVersion(v) == manifest.NPMVersion(version)
							return true
						}
					}
					if d == "." || d == "/" {
						break
					}
				}
			}
			return true
		}

		// Lockfile without install paths or importers (yarn.lock, or a
		// minimal pnpm lockfile with only packages:): accept only when
		// one version of name is pinned anywhere in the lockfile.
		var unique string
		for _, v := range ps[name] {
			nv := manifest.NPMVersion(v)
			if unique == "" {
				unique = nv
			} else if unique != nv {
				return true // ambiguous
			}
		}
		matched = unique != "" && unique == manifest.NPMVersion(version)
		return true
	})
	return matched
}

// npmTarget is where and at what an npm package a want resolves to
// should be installed: dir, the repository-relative directory whose
// node_modules holds it ("." for the repository root, or a subproject /
// workspace such as "apps/web"); version, the lockfile's pin for it; and
// hashes, the integrity hashes recorded for that entry.
type npmTarget struct {
	dir, version string
	hashes       []string
}

// npmInstallDir returns where the nearest lockfile installs w, at the
// version and with the hashes of the entry its resolution path reaches
// (so npmInstalled / npmPinned will validate it): for path-keyed
// lockfiles the install path, for pnpm the importer or the importing
// package's dependency edge. A lockfile without either (yarn.lock, a
// minimal pnpm lockfile) installs at its own directory, only when it pins
// one version of w's name. ok is false when the lockfile doesn't pin w
// along its resolution path, or the version can't be told.
func (l *libraryLookup) npmInstallDir(w libraryWant) (npmTarget, bool) {
	var t npmTarget
	ok := false
	startDir := w.startDir
	if startDir == "" {
		startDir = path.Dir(w.from)
	}
	l.nearestPins(w.from, false, []string{w.name}, func(lockPath string, ps manifest.Pins) bool {
		lockDir := path.Dir(lockPath)
		lp := l.lockPaths[lockPath]
		// versionHashes are the hashes the lockfile records for name at v,
		// exactly as pinned: for entries without their own. Build metadata
		// (1.2.3+a, 1.2.3+b) tells artifacts apart, though the request
		// leaves it out.
		versionHashes := func(v string) []string {
			return slices.Clone(l.lockHashes[lockPath][w.name+"@"+v])
		}

		if !lp.Exact && w.fromPkg != "" && len(lp.PkgDeps) > 0 {
			if deps, has := lp.PkgDeps[w.fromPkg]; has {
				if v, hasEdge := deps[w.name]; hasEdge && v != "" {
					t, ok = npmTarget{dir: lockDir, version: v, hashes: versionHashes(v)}, true
				}
			}
			return true
		}

		if lp.Exact || lp.HasImporters {
			if relStart, inLock := relUnder(lockDir, startDir); inLock {
				for d := relStart; ; d = path.Dir(d) {
					if path.Base(d) != "node_modules" {
						candKey := path.Join(d, "node_modules", w.name)
						if v, found := lp.Paths[candKey]; found {
							if v != "" {
								hs := lp.PathHashes[candKey]
								if !lp.Exact {
									hs = versionHashes(v)
								}
								t, ok = npmTarget{dir: path.Join(lockDir, d), version: v, hashes: hs}, true
							}
							return true
						}
					}
					if d == "." || d == "/" {
						break
					}
				}
			}
			return true
		}

		// Several pins (builds of a version too): unknown.
		if vs := ps[w.name]; len(vs) == 1 {
			t, ok = npmTarget{dir: lockDir, version: vs[0], hashes: versionHashes(vs[0])}, true
		}
		return true
	})
	return t, ok
}

// relUnder returns p relative to base when p is base or inside it.
func relUnder(base, p string) (string, bool) {
	base, p = path.Clean(base), path.Clean(p)
	if base == "." {
		if p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
			return "", false
		}
		return p, true
	}
	if p == base {
		return ".", true
	}
	if rest, ok := strings.CutPrefix(p, base+"/"); ok {
		return rest, true
	}
	return "", false
}

// pinVersions returns the versions the lockfile nearest above the file
// from pins name at: an npm package's, or a Python distribution's when
// python. None without a lockfile, or for a name it doesn't pin.
func (l *libraryLookup) pinVersions(from, name string, python bool) []string {
	var vs []string
	l.nearestPins(from, python, []string{name}, func(_ string, ps manifest.Pins) bool {
		for _, v := range ps[manifest.PinName(name, python)] {
			if !slices.Contains(vs, v) {
				vs = append(vs, v)
			}
		}
		return false
	})
	slices.Sort(vs)
	return vs
}

// nearestPins calls f with the pins of the lockfile nearest above the file
// from: an npm lockfile, or a Python one when python. For Python, a
// directory without a lockfile but with requirements files is the
// nearest when one of them names any of names (see requirementsFiles):
// f is called with each of those files' pins, until it returns true.
func (l *libraryLookup) nearestPins(from string, python bool, names []string, f func(string, manifest.Pins) bool) {
	files := npmLockfiles
	if python {
		files = pyLockfiles
	}

	for d := path.Dir(from); ; d = path.Dir(d) {
		for _, lf := range files {
			if ps, ok := l.lockPins(path.Join(d, lf)); ok {
				f(path.Join(d, lf), ps)
				return
			}
		}
		if python {
			if reqs := l.requirementsFiles(d, names); len(reqs) > 0 {
				for _, r := range reqs {
					if ps, ok := l.lockPins(r); ok && f(r, ps) {
						break
					}
				}
				return
			}
		}
		if d == "." || d == "/" {
			return
		}
	}
}

// requirementsFiles returns the requirements files of the directory dir
// (requirements*.txt, requirements/*.txt) that may pin one of the
// distributions names: requirements.txt, and those naming one, found by
// search. A directory whose other files don't name them counts as having
// none.
func (l *libraryLookup) requirementsFiles(dir string, names []string) []string {
	var files []string
	if _, ok := l.lockPins(path.Join(dir, "requirements.txt")); ok {
		files = append(files, path.Join(dir, "requirements.txt"))
	}

	// The spellings a requirement may give a name, which pip matches
	// alike: -, _ and . are one, and case doesn't count.
	words := map[string]bool{}
	for _, name := range names {
		n := strings.NewReplacer("_", "-", ".", "-").Replace(strings.ToLower(name))
		for _, sep := range []string{"-", "_", "."} {
			words[strings.ReplaceAll(n, "-", sep)] = true
		}
	}
	for _, w := range slices.Sorted(maps.Keys(words)) {
		for _, p := range l.r.grepFold(w, []string{"*requirements*.txt"}) {
			if isRequirements(p) && (path.Dir(p) == dir || path.Dir(p) == path.Join(dir, "requirements")) && !slices.Contains(files, p) {
				files = append(files, p)
			}
		}
	}
	return files
}

// lockPins returns the pins of the lockfile p, cached; false if there is
// none.
func (l *libraryLookup) lockPins(p string) (manifest.Pins, bool) {
	if ps, ok := l.locks[p]; ok {
		return ps, ps != nil
	}
	l.locks[p] = nil

	src, err := l.r.read(p)
	if err != nil {
		return nil, false
	}

	ps, hs := manifest.Pins{}, manifest.Hashes{}
	var lp manifest.LockPathPins
	switch base := path.Base(p); {
	case isRequirements(p):
		manifest.RequirementsPins(src, ps, hs)
	case base == "package-lock.json", base == "npm-shrinkwrap.json":
		manifest.NPMLockPins(src, ps, hs, &lp)
	case base == "pnpm-lock.yaml":
		manifest.PnpmLockPins(src, ps, hs, &lp)
	case base == "yarn.lock":
		manifest.YarnLockPins(src, ps, hs)
	case base == "bun.lock":
		manifest.BunLockPins(src, ps, hs, &lp)
	case base == "uv.lock", base == "poetry.lock", base == "pdm.lock":
		manifest.TOMLLockPins(src, ps, hs)
	case base == "Pipfile.lock":
		manifest.PipfileLockPins(src, ps, hs)
	}

	for _, vs := range ps {
		slices.Sort(vs)
	}
	l.locks[p] = ps
	if l.lockHashes == nil {
		l.lockHashes = map[string]manifest.Hashes{}
	}
	l.lockHashes[p] = hs
	if l.lockPaths == nil {
		l.lockPaths = map[string]manifest.LockPathPins{}
	}
	l.lockPaths[p] = lp
	return ps, true
}

// dependencyWord is a word of a dependency file's line that may name a
// package: zod, @scope/name, node_modules/zod, zod@^3.22.0, confluent-kafka.
var dependencyWord = regexp.MustCompile(`@?[A-Za-z0-9][A-Za-z0-9@/._~-]*`)

// pkgChanged reports whether the change may add or re-pin the package
// name (as changedPackages normalizes it).
func (l *libraryLookup) pkgChanged(name string) bool {
	return l.allChanged || l.changedPkgs[name]
}

// changedPackages returns the names of the packages the change adds,
// re-pins or replaces, normalized for both ecosystems (see manifest.PinName):
// every word on a line the diff adds to a lockfile or manifest, and the
// names of the entries the line is in (a lockfile's version or hash line
// names no package); every word on a line it deletes from one (a deleted
// lockfile's packages fall back to another's pins); and every word of one
// it moves or copies (the pins now govern other files). It errs towards
// more: a package wrongly in it only loses its doc comments. known is
// false when a dependency file the diff changes can't be read on its new
// side, or doesn't hold the lines the diff adds: any package may be
// re-pinned then.
func (l *libraryLookup) changedPackages(diff string) (changed map[string]bool, known bool) {
	out := map[string]bool{}
	known = true
	mark := func(s string) {
		s = strings.Trim(s, "\"'/")
		if i := strings.LastIndex("/"+s, "/node_modules/"); i >= 0 {
			s = s[i+len("node_modules/"):]
		}
		if i := strings.LastIndex(s, "@"); i > 0 {
			s = s[:i]
		}
		// pnpm 5's /name/version too.
		for _, n := range []string{s, path.Dir(s)} {
			if n != "" && n != "." {
				out[n] = true
				out[manifest.PinName(n, true)] = true
			}
		}
	}
	markWords := func(line string) {
		for _, w := range dependencyWord.FindAllString(line, -1) {
			mark(w)
		}
	}

	for p, lines := range addedLines(diff) {
		if !isDependencyFile(p) || isCargoDependencyFile(p) {
			continue
		}

		src, err := l.r.read(p)
		if err != nil {
			known = false
			continue
		}
		all := strings.Split(string(src), "\n")
		entries := entryChains(p, all)
		for n := range lines {
			if n < 1 || n > len(all) {
				known = false
				continue
			}
			markWords(all[n-1])
			for e := entries[n-1]; e != nil; e = e.parent {
				for _, w := range e.names {
					mark(w)
				}
			}
		}
	}

	for p, lines := range deletedLines(diff) {
		if !isDependencyFile(p) || isCargoDependencyFile(p) {
			continue
		}

		for _, line := range lines {
			markWords(line)
		}
	}

	for _, sec := range cargoDiffSections(diff) {
		if sec.isCopy || sec.isRename {
			continue
		}

		var oldSrc, newSrc []byte
		var ok bool
		filePath := sec.newPath
		if filePath == "" {
			filePath = sec.oldPath
		}

		switch {
		case sec.isDeleted:
			if len(sec.hunks) != 1 || sec.hunks[0].oldStart != 1 || sec.hunks[0].newStart != 0 || sec.hunks[0].newCount != 0 {
				known = false
				continue
			}
			oldSrc, ok = reverseApplyHunks(nil, sec.hunks)
		case sec.isNew:
			src, err := l.r.read(sec.newPath)
			if err != nil {
				known = false
				continue
			}
			newSrc = src
			ok = true
		default:
			src, err := l.r.read(sec.newPath)
			if err != nil {
				known = false
				continue
			}
			newSrc = src
			oldSrc, ok = reverseApplyHunks(newSrc, sec.hunks)
		}
		if !ok {
			known = false
			continue
		}

		var names []string
		if path.Base(filePath) == "Cargo.lock" {
			names, ok = cargoLockChanged(oldSrc, newSrc)
		} else {
			names, ok = cargoTomlChanged(oldSrc, newSrc)
		}
		if !ok {
			known = false
			continue
		}
		for _, name := range names {
			mark(name)
		}
	}

	for _, mv := range movedFiles(diff) {
		// A copy leaves its source in place.
		if !isDependencyFile(mv.to) && (mv.copy || !isDependencyFile(mv.from)) {
			continue
		}
		src, err := l.r.repo.NewSideFile(l.r.ctx, mv.to)
		if err != nil {
			known = false
			continue
		}
		for line := range strings.SplitSeq(string(src), "\n") {
			markWords(line)
		}
	}

	return out, known
}

// deletedLines returns, per file on the diff's old side, the text of the
// lines it deletes; not a copy's, whose source stays as it was.
func deletedLines(diff string) map[string][]string {
	out := map[string][]string{}
	var file string
	inHunk, copied := false, false
	for l := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			file, inHunk, copied = "", false, false
		case !inHunk && strings.HasPrefix(l, "copy from "):
			copied = true
		case copied:
		case !inHunk && strings.HasPrefix(l, "--- "):
			// As the new side's header, a/ for b/.
			file = strings.TrimPrefix(NewFilePath("+++ "+strings.TrimPrefix(l, "--- ")), "a/")
		case strings.HasPrefix(l, "@@ "):
			inHunk = true
		case inHunk && file != "" && strings.HasPrefix(l, "-"):
			out[file] = append(out[file], l[1:])
		}
	}
	return out
}

// deletedFiles returns the files the diff deletes.
func deletedFiles(diff string) []string {
	var out []string
	deleted := false
	for l := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			deleted = false
		case strings.HasPrefix(l, "deleted file mode "):
			deleted = true
		case deleted && strings.HasPrefix(l, "--- "):
			if p := strings.TrimPrefix(NewFilePath("+++ "+strings.TrimPrefix(l, "--- ")), "a/"); p != "" {
				out = append(out, p)
			}
			deleted = false
		}
	}
	return out
}

// move is a file the diff renames or copies.
type move struct {
	from, to string
	copy     bool
}

// movedFiles returns the files the diff renames or copies, from git's
// extended headers ("rename from <path>", "copy to <path>"), whose paths
// git may quote.
func movedFiles(diff string) []move {
	var out []move
	var from string
	inHunk, copied := false, false
	unquote := func(p string) string {
		if strings.HasPrefix(p, "\"") {
			u, err := strconv.Unquote(p)
			if err != nil {
				return ""
			}
			return u
		}
		return p
	}
	for l := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			from, inHunk = "", false
		case inHunk:
		case strings.HasPrefix(l, "@@ "):
			inHunk = true
		case strings.HasPrefix(l, "rename from "):
			from, copied = unquote(strings.TrimPrefix(l, "rename from ")), false
		case strings.HasPrefix(l, "copy from "):
			from, copied = unquote(strings.TrimPrefix(l, "copy from ")), true
		case strings.HasPrefix(l, "rename to "), strings.HasPrefix(l, "copy to "):
			_, to, _ := strings.Cut(l, " to ")
			if to = unquote(to); from != "" && to != "" {
				out = append(out, move{from, to, copied})
			}
		}
	}
	return out
}

// entry is a lockfile entry a line is in: the package names its key
// gives, and the entry it is in.
type entry struct {
	names  []string
	parent *entry
}

// entryChains returns, for each of lines (of the dependency file p), the
// innermost lockfile entry it is in, nil for none, in one pass: a TOML
// lockfile's [[package]] by its name; a requirements file's requirement a
// continued line is part of; a JSON file's enclosing keys, by its
// brackets (a Pipfile.lock hash is in "hashes", in its package's key);
// else the lines a line is nested in by indentation, each above and
// indented less than the one before. Cargo.toml and Cargo.lock are
// handled by decode-and-compare in changedPackages.
func entryChains(p string, lines []string) []*entry {
	switch base := path.Base(p); {
	case isRequirements(p):
		return requirementChains(lines)
	case base == "uv.lock" || base == "poetry.lock" || base == "pdm.lock":
		return pyLockChains(lines)
	case jsonDependencyFiles[base]:
		return jsonChains(lines)
	default:
		return indentChains(lines, base == "yarn.lock")
	}
}

func isCargoDependencyFile(p string) bool {
	base := path.Base(p)
	return base == "Cargo.toml" || base == "Cargo.lock"
}

type cargoDiffSection struct {
	oldPath   string
	newPath   string
	isNew     bool
	isDeleted bool
	isCopy    bool
	isRename  bool
	hunks     []diffHunk
}

type diffHunk struct {
	oldStart int
	oldCount int
	newStart int
	newCount int
	lines    []hunkLine
}

type hunkLine struct {
	op   byte
	text string
}

func parseHunkHeader(line string) (diffHunk, bool) {
	rest, ok := strings.CutPrefix(line, "@@ -")
	if !ok {
		return diffHunk{}, false
	}
	oldPart, rest, ok := strings.Cut(rest, " +")
	if !ok {
		return diffHunk{}, false
	}
	newPart, _, ok := strings.Cut(rest, " @@")
	if !ok {
		return diffHunk{}, false
	}

	parseRange := func(s string) (start, count int, ok bool) {
		a, b, hasComma := strings.Cut(s, ",")
		start, err := strconv.Atoi(a)
		if err != nil || start < 0 {
			return 0, 0, false
		}
		if !hasComma {
			return start, 1, true
		}
		count, err = strconv.Atoi(b)
		if err != nil || count < 0 {
			return 0, 0, false
		}
		return start, count, true
	}

	os, oc, ok := parseRange(oldPart)
	if !ok {
		return diffHunk{}, false
	}
	ns, nc, ok := parseRange(newPart)
	if !ok {
		return diffHunk{}, false
	}
	return diffHunk{
		oldStart: os,
		oldCount: oc,
		newStart: ns,
		newCount: nc,
	}, true
}

func cargoDiffSections(diff string) []cargoDiffSection {
	var sections []cargoDiffSection
	var cur *cargoDiffSection
	var curHunk *diffHunk
	inHunk := false

	flushHunk := func() {
		if cur != nil && curHunk != nil {
			cur.hunks = append(cur.hunks, *curHunk)
			curHunk = nil
		}
	}
	flushSection := func() {
		flushHunk()
		if cur != nil && (isCargoDependencyFile(cur.newPath) || isCargoDependencyFile(cur.oldPath)) {
			sections = append(sections, *cur)
		}
		cur = nil
		inHunk = false
	}

	for l := range strings.SplitSeq(diff, "\n") {
		if strings.HasPrefix(l, "diff --git ") {
			flushSection()
			cur = &cargoDiffSection{}
			continue
		}
		if cur == nil {
			continue
		}
		if !inHunk {
			switch {
			case strings.HasPrefix(l, "new file mode "):
				cur.isNew = true
			case strings.HasPrefix(l, "deleted file mode "):
				cur.isDeleted = true
			case strings.HasPrefix(l, "copy from "):
				cur.isCopy = true
			case strings.HasPrefix(l, "rename from "):
				cur.isRename = true
			case strings.HasPrefix(l, "--- "):
				raw := strings.TrimPrefix(l, "--- ")
				if raw == "/dev/null" {
					cur.isNew = true
				} else {
					cur.oldPath = strings.TrimPrefix(NewFilePath("+++ "+raw), "a/")
				}
			case strings.HasPrefix(l, "+++ "):
				raw := strings.TrimPrefix(l, "+++ ")
				if raw == "/dev/null" {
					cur.isDeleted = true
				} else {
					cur.newPath = NewFilePath(l)
				}
			case strings.HasPrefix(l, "@@ "):
				inHunk = true
				if h, ok := parseHunkHeader(l); ok {
					curHunk = &h
				} else {
					curHunk = &diffHunk{oldCount: -1, newCount: -1}
				}
			}
			continue
		}
		if strings.HasPrefix(l, "@@ ") {
			flushHunk()
			if h, ok := parseHunkHeader(l); ok {
				curHunk = &h
			} else {
				curHunk = &diffHunk{oldCount: -1, newCount: -1}
			}
			continue
		}
		if curHunk == nil || l == "" || strings.HasPrefix(l, `\`) {
			continue
		}
		if op := l[0]; op == ' ' || op == '+' || op == '-' {
			curHunk.lines = append(curHunk.lines, hunkLine{op: op, text: l[1:]})
		}
	}
	flushSection()
	return sections
}

func reverseApplyHunks(newSrc []byte, hunks []diffHunk) ([]byte, bool) {
	text := string(newSrc)
	trailingNL := strings.HasSuffix(text, "\n")
	if trailingNL {
		text = strings.TrimSuffix(text, "\n")
	}
	var newLines []string
	if text != "" {
		newLines = strings.Split(text, "\n")
	}

	var oldLines []string
	cursor := 0
	for _, h := range hunks {
		if h.oldCount < 0 || h.newCount < 0 {
			return nil, false
		}
		target := h.newStart - 1
		if h.newCount == 0 {
			target = h.newStart
		}
		if target < cursor || target > len(newLines) {
			return nil, false
		}
		oldLines = append(oldLines, newLines[cursor:target]...)
		newIdx := target
		seenOld := 0
		seenNew := 0
		for _, hl := range h.lines {
			switch hl.op {
			case ' ':
				if newIdx >= len(newLines) || newLines[newIdx] != hl.text {
					return nil, false
				}
				oldLines = append(oldLines, hl.text)
				newIdx++
				seenOld++
				seenNew++
			case '+':
				if newIdx >= len(newLines) || newLines[newIdx] != hl.text {
					return nil, false
				}
				newIdx++
				seenNew++
			case '-':
				oldLines = append(oldLines, hl.text)
				seenOld++
			default:
				return nil, false
			}
		}
		if seenOld != h.oldCount || seenNew != h.newCount {
			return nil, false
		}
		cursor = newIdx
	}
	oldLines = append(oldLines, newLines[cursor:]...)

	out := strings.Join(oldLines, "\n")
	if trailingNL && out != "" {
		out += "\n"
	}
	return []byte(out), true
}

type cargoLockOwner struct {
	name    string
	version string
	source  string
}

func cargoLockChanged(oldSrc, newSrc []byte) ([]string, bool) {
	oldPkgs, oldEdges, oldMeta, ok := cargoLockPackageSets(oldSrc)
	if !ok {
		return nil, false
	}
	newPkgs, newEdges, newMeta, ok := cargoLockPackageSets(newSrc)
	if !ok {
		return nil, false
	}
	if oldMeta != newMeta {
		return nil, false
	}

	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	markEdgeDiff := func(owner cargoLockOwner) {
		od := oldEdges[owner]
		nd := newEdges[owner]
		for edge := range od {
			if !nd[edge] {
				depName, _, _ := manifest.ParseCargoLockDep(edge)
				add(depName)
			}
		}
		for edge := range nd {
			if !od[edge] {
				depName, _, _ := manifest.ParseCargoLockDep(edge)
				add(depName)
			}
		}
	}

	for name, newSet := range newPkgs {
		if !maps.Equal(oldPkgs[name], newSet) {
			add(name)
		}
	}
	for name := range oldPkgs {
		if _, exists := newPkgs[name]; !exists {
			add(name)
		}
	}
	for owner := range newEdges {
		if !maps.Equal(oldEdges[owner], newEdges[owner]) {
			markEdgeDiff(owner)
		}
	}
	for owner := range oldEdges {
		if _, exists := newEdges[owner]; !exists {
			markEdgeDiff(owner)
		}
	}
	return out, true
}

func cargoLockPackageSets(src []byte) (pkgs map[string]map[string]bool, edges map[cargoLockOwner]map[string]bool, meta string, ok bool) {
	pkgs = map[string]map[string]bool{}
	edges = map[cargoLockOwner]map[string]bool{}
	if len(strings.TrimSpace(string(src))) == 0 {
		return pkgs, edges, "", true
	}

	var doc map[string]any
	if err := toml.Unmarshal(src, &doc); err != nil {
		return nil, nil, "", false
	}
	if rawMeta, exists := doc["metadata"]; exists {
		b, err := json.Marshal(rawMeta)
		if err != nil {
			return nil, nil, "", false
		}
		meta = string(b)
	}
	rawPkgs, exists := doc["package"]
	if !exists {
		return pkgs, edges, meta, true
	}
	pkgSlice, ok := rawPkgs.([]any)
	if !ok {
		return nil, nil, "", false
	}

	for _, item := range pkgSlice {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, nil, "", false
		}
		name, ok := m["name"].(string)
		if !ok || name == "" {
			return nil, nil, "", false
		}
		sig, ver, pkgSrc, deps, ok := cargoLockEntrySig(m)
		if !ok {
			return nil, nil, "", false
		}
		if pkgs[name] == nil {
			pkgs[name] = map[string]bool{}
		}
		pkgs[name][sig] = true
		if len(deps) > 0 {
			owner := cargoLockOwner{
				name:    name,
				version: ver,
				source:  pkgSrc,
			}
			if edges[owner] == nil {
				edges[owner] = map[string]bool{}
			}
			for _, d := range deps {
				edges[owner][d] = true
			}
		}
	}
	return pkgs, edges, meta, true
}

func cargoLockEntrySig(m map[string]any) (sig, ver, src string, deps []string, ok bool) {
	strField := func(k string) (string, bool) {
		v, ok := m[k]
		if !ok {
			return "", true
		}
		s, ok := v.(string)
		return s, ok
	}
	ver, ok = strField("version")
	if !ok {
		return "", "", "", nil, false
	}
	src, ok = strField("source")
	if !ok {
		return "", "", "", nil, false
	}
	sum, ok := strField("checksum")
	if !ok {
		return "", "", "", nil, false
	}

	if rawDeps, exists := m["dependencies"]; exists {
		ds, ok := rawDeps.([]any)
		if !ok {
			return "", "", "", nil, false
		}
		deps = make([]string, 0, len(ds))
		for _, d := range ds {
			s, ok := d.(string)
			if !ok {
				return "", "", "", nil, false
			}
			deps = append(deps, s)
		}
		slices.Sort(deps)
	}

	b, err := json.Marshal(struct {
		Version      string   `json:"version"`
		Source       string   `json:"source"`
		Checksum     string   `json:"checksum"`
		Dependencies []string `json:"dependencies"`
	}{
		Version:      ver,
		Source:       src,
		Checksum:     sum,
		Dependencies: deps,
	})
	if err != nil {
		return "", "", "", nil, false
	}
	return string(b), ver, src, deps, true
}

type cargoDepEntry struct {
	key  string
	pkg  string
	json string
}

func cargoTomlChanged(oldSrc, newSrc []byte) ([]string, bool) {
	oldEntries, oldReplace, ok := cargoTomlDepEntries(oldSrc)
	if !ok {
		return nil, false
	}
	newEntries, newReplace, ok := cargoTomlDepEntries(newSrc)
	if !ok {
		return nil, false
	}
	if oldReplace != newReplace {
		return nil, false
	}

	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}

	for id, ne := range newEntries {
		oe, exists := oldEntries[id]
		if !exists || oe.json != ne.json {
			add(ne.key)
			add(ne.pkg)
			if exists {
				add(oe.pkg)
			}
		}
	}
	for id, oe := range oldEntries {
		if _, exists := newEntries[id]; !exists {
			add(oe.key)
			add(oe.pkg)
		}
	}
	return out, true
}

func cargoTomlDepEntries(src []byte) (entries map[string]cargoDepEntry, replace string, ok bool) {
	entries = map[string]cargoDepEntry{}
	if len(strings.TrimSpace(string(src))) == 0 {
		return entries, "", true
	}

	var doc map[string]any
	if err := toml.Unmarshal(src, &doc); err != nil {
		return nil, "", false
	}

	addTable := func(prefix string, raw any) {
		tbl, ok := raw.(map[string]any)
		if !ok {
			return
		}
		for k, v := range tbl {
			b, err := json.Marshal(v)
			if err != nil {
				continue
			}
			pkg := ""
			if vm, ok := v.(map[string]any); ok {
				if p, ok := vm["package"].(string); ok {
					pkg = p
				}
			}
			id := prefix + "\x00" + k
			entries[id] = cargoDepEntry{
				key:  k,
				pkg:  pkg,
				json: string(b),
			}
		}
	}

	hasMixedAliases := func(tbl map[string]any) bool {
		_, hasDevHyphen := tbl["dev-dependencies"]
		_, hasDevUnder := tbl["dev_dependencies"]
		if hasDevHyphen && hasDevUnder {
			return true
		}
		_, hasBuildHyphen := tbl["build-dependencies"]
		_, hasBuildUnder := tbl["build_dependencies"]
		return hasBuildHyphen && hasBuildUnder
	}
	if hasMixedAliases(doc) {
		return nil, "", false
	}

	depTables := []struct {
		raw   string
		canon string
	}{
		{raw: "dependencies", canon: "dependencies"},
		{raw: "dev-dependencies", canon: "dev-dependencies"},
		{raw: "dev_dependencies", canon: "dev-dependencies"},
		{raw: "build-dependencies", canon: "build-dependencies"},
		{raw: "build_dependencies", canon: "build-dependencies"},
	}
	for _, dt := range depTables {
		if raw, ok := doc[dt.raw]; ok {
			addTable(dt.canon, raw)
		}
	}
	if ws, ok := doc["workspace"].(map[string]any); ok {
		if raw, ok := ws["dependencies"]; ok {
			addTable("workspace.dependencies", raw)
		}
	}
	if target, ok := doc["target"].(map[string]any); ok {
		for tgtName, rawTgt := range target {
			tgtTbl, ok := rawTgt.(map[string]any)
			if !ok {
				continue
			}
			if hasMixedAliases(tgtTbl) {
				return nil, "", false
			}
			for _, dt := range depTables {
				if raw, ok := tgtTbl[dt.raw]; ok {
					addTable("target."+tgtName+"."+dt.canon, raw)
				}
			}
		}
	}
	if patch, ok := doc["patch"].(map[string]any); ok {
		for regName, rawReg := range patch {
			addTable("patch."+regName, rawReg)
		}
	}
	if raw, ok := doc["replace"]; ok {
		b, err := json.Marshal(raw)
		if err != nil {
			return nil, "", false
		}
		replace = string(b)
	}
	return entries, replace, true
}

// jsonDependencyFiles are the dependency files that are JSON (bun.lock's
// with trailing commas).
var jsonDependencyFiles = set("package.json", "package-lock.json", "npm-shrinkwrap.json", "bun.lock", "Pipfile.lock")

// requirementChains gives each line of a requirement continued with \ the
// requirement's first line.
func requirementChains(lines []string) []*entry {
	out := make([]*entry, len(lines))
	var cur *entry
	for i, line := range lines {
		if i > 0 && strings.HasSuffix(strings.TrimRight(lines[i-1], " \t\r"), "\\") && cur != nil {
			out[i] = cur
			continue
		}
		cur = &entry{names: dependencyWord.FindAllString(line, -1)}
	}
	return out
}

// pyLockChains gives each line from a [[package]] table to the next the
// table's name.
func pyLockChains(lines []string) []*entry {
	out := make([]*entry, len(lines))
	var cur *entry
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "[[package]]" {
			cur = &entry{}
			continue
		}
		if cur == nil {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && cur.names == nil && strings.TrimSpace(k) == "name" {
			cur.names = []string{strings.Trim(strings.TrimSpace(v), "\"'")}
		}
		out[i] = cur
	}
	return out
}

// jsonChains gives each line the objects and arrays open at its start,
// named by their keys, and the key whose value it continues, whatever the
// layout. Keys are decoded as JSON strings; comments (bun.lock's JSONC)
// are skipped.
func jsonChains(lines []string) []*entry {
	out := make([]*entry, len(lines))
	var stack []*entry
	var str strings.Builder
	inString, escaped, inBlock := false, false, false
	last, key := "", ""
	top := func() *entry {
		if len(stack) == 0 {
			return nil
		}
		return stack[len(stack)-1]
	}
	named := func(key string, parent *entry) *entry {
		return &entry{names: dependencyWord.FindAllString(key, -1), parent: parent}
	}
	for i, line := range lines {
		out[i] = top()
		if key != "" {
			// A value on the lines after its key.
			out[i] = named(key, out[i])
		}
		for j := 0; j < len(line); j++ {
			c := line[j]
			switch {
			case inBlock:
				if c == '*' && j+1 < len(line) && line[j+1] == '/' {
					inBlock = false
					j++
				}
			case inString && escaped:
				escaped = false
				str.WriteByte(c)
			case inString && c == '\\':
				escaped = true
				str.WriteByte(c)
			case inString && c == '"':
				inString, last = false, jsonString(str.String())
			case inString:
				str.WriteByte(c)
			case c == '/' && j+1 < len(line) && line[j+1] == '/':
				j = len(line)
			case c == '/' && j+1 < len(line) && line[j+1] == '*':
				inBlock = true
				j++
			case c == '"':
				inString = true
				str.Reset()
			case c == ':':
				key, last = last, ""
				// The key's own line, wherever the key was, with what
				// the line already continues.
				out[i] = named(key, out[i])
			case c == '{' || c == '[':
				stack = append(stack, named(key, top()))
				key, last = "", ""
			case c == '}' || c == ']':
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
				key, last = "", ""
			case c == ',':
				key, last = "", ""
			}
		}
	}
	return out
}

// jsonString decodes the body of a JSON string, escapes included; one
// that doesn't decode is kept as written (its file doesn't parse, so
// pins nothing).
func jsonString(raw string) string {
	var s string
	if json.Unmarshal([]byte(`"`+raw+`"`), &s) != nil {
		return raw
	}
	return s
}

// indentChains gives each line the nearest line above indented less, and
// so on outwards: the keys of YAML and yarn.lock entries (yarn's headers
// read by manifest.YarnHeaderNames).
func indentChains(lines []string, yarn bool) []*entry {
	indent := func(s string) int { return len(s) - len(strings.TrimLeft(s, " \t")) }
	out := make([]*entry, len(lines))
	type open struct {
		indent int
		e      *entry
	}
	var stack []open
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		in := indent(line)
		for len(stack) > 0 && stack[len(stack)-1].indent >= in {
			stack = stack[:len(stack)-1]
		}
		var parent *entry
		if len(stack) > 0 {
			parent = stack[len(stack)-1].e
		}
		out[i] = parent

		key := strings.TrimSpace(line)
		key = strings.TrimSuffix(strings.TrimSuffix(key, "{"), " ")
		key = strings.TrimSuffix(key, ":")
		names := dependencyWord.FindAllString(key, -1)
		if yarn {
			names = manifest.YarnHeaderNames(key)
		}
		stack = append(stack, open{in, &entry{names: names, parent: parent}})
	}
	return out
}

// Cargo.toml dependency resolution: which crates.io crates a Rust file's
// nearest package declares, with hyphen-to-underscore normalization,
// package renames, workspace inheritance, and exclusion of path, git,
// alternate-registry, workspace-member and standard crates.

// rustStdCrates are Rust's standard library crates, left out like Go's
// standard library.
var rustStdCrates = set("std", "core", "alloc", "proc_macro", "test")

// rustCrateIdent returns the identifier Rust code uses for a Cargo crate
// name: hyphens become underscores.
func rustCrateIdent(name string) string {
	return strings.ReplaceAll(name, "-", "_")
}

// cargoManifest reads and caches dir's Cargo.toml, or returns nil if
// there is none.
func (r *related) cargoManifest(dir string) *manifest.CargoManifest {
	if r.cargoManifests == nil {
		r.cargoManifests = map[string]*manifest.CargoManifest{}
	}
	if m, ok := r.cargoManifests[dir]; ok {
		return m
	}

	var m *manifest.CargoManifest
	if src, err := r.read(path.Join(dir, "Cargo.toml")); err == nil {
		m = &manifest.CargoManifest{}
		if err := toml.Unmarshal(src, m); err != nil {
			m = &manifest.CargoManifest{Invalid: true}
		}
	}

	r.cargoManifests[dir] = m
	return m
}

// nearestCargoPackage walks up from from's directory to the repository
// root and returns the nearest Cargo.toml with a [package]. An invalid
// Cargo.toml, or a virtual workspace root without [package], stops the
// walk.
func (r *related) nearestCargoPackage(from string) (string, *manifest.CargoManifest) {
	for d := path.Dir(from); ; d = path.Dir(d) {
		m := r.cargoManifest(d)
		switch {
		case m == nil:
		case m.Invalid:
			return "", nil
		case m.Package != nil:
			return d, m
		case m.Workspace != nil:
			return "", nil
		}

		if d == "." || d == "/" {
			return "", nil
		}
	}
}

// cargoWorkspaceRoot returns the workspace root governing pkg at pkgDir,
// if any.
func (r *related) cargoWorkspaceRoot(pkgDir string, pkg *manifest.CargoManifest) (string, *manifest.CargoManifest, bool) {
	if pkg.Workspace != nil {
		return pkgDir, pkg, true
	}

	if pkg.Package != nil && pkg.Package.Workspace != "" {
		wsDir := path.Clean(path.Join(pkgDir, pkg.Package.Workspace))
		if strings.HasPrefix(wsDir, "..") || strings.HasPrefix(wsDir, "/") {
			return "", nil, false
		}
		ws := r.cargoManifest(wsDir)
		if ws == nil || ws.Invalid || ws.Workspace == nil {
			return "", nil, false
		}
		return wsDir, ws, true
	}

	for d := path.Dir(pkgDir); ; d = path.Dir(d) {
		if d == pkgDir {
			break
		}
		cm := r.cargoManifest(d)
		switch {
		case cm == nil:
		case cm.Invalid:
			return "", nil, false
		case cm.Workspace != nil:
			if rel, ok := relUnder(d, pkgDir); ok && cargoExcluded(rel, cm.Workspace.Exclude) {
				return "", nil, false
			}
			return d, cm, true
		}

		if d == "." || d == "/" {
			break
		}
	}

	return "", nil, false
}

// cargoWorkspaceMembers returns the normalized Rust crate identifiers of
// every package belonging to the workspace at wsDir.
func (r *related) cargoWorkspaceMembers(wsDir string, ws *manifest.CargoManifest) map[string]bool {
	if r.cargoMembers == nil {
		r.cargoMembers = map[string]map[string]bool{}
	}
	if cached, ok := r.cargoMembers[wsDir]; ok {
		return cached
	}

	members := map[string]bool{}
	addNames := func(m *manifest.CargoManifest) {
		if m == nil || m.Invalid {
			return
		}
		if m.Package != nil && m.Package.Name != "" {
			members[rustCrateIdent(m.Package.Name)] = true
		}
		if m.Lib != nil && m.Lib.Name != "" {
			members[rustCrateIdent(m.Lib.Name)] = true
		}
	}

	if ws.Package != nil {
		addNames(ws)
	}

	var candidates []string
	if found, err := r.repo.Grep(r.ctx, "package", "*Cargo.toml"); err == nil {
		candidates = append(candidates, found...)
	}
	for _, pat := range ws.Workspace.Members {
		if !strings.ContainsAny(pat, "*?[") {
			candidates = append(candidates, path.Clean(path.Join(wsDir, pat, "Cargo.toml")))
		}
	}
	for p := range r.diffFiles {
		if path.Base(p) == "Cargo.toml" {
			candidates = append(candidates, p)
		}
	}

	slices.Sort(candidates)
	for _, p := range slices.Compact(candidates) {
		if path.Base(p) != "Cargo.toml" {
			continue
		}
		dir := path.Dir(p)
		rel, ok := relUnder(wsDir, dir)
		if !ok || rel == "." {
			continue
		}
		if !cargoMatchesAny(rel, ws.Workspace.Members) || cargoExcluded(rel, ws.Workspace.Exclude) {
			continue
		}
		addNames(r.cargoManifest(dir))
	}

	r.cargoMembers[wsDir] = members
	return members
}

// cargoMatchesAny reports whether rel matches any Cargo workspace glob in
// patterns.
func cargoMatchesAny(rel string, patterns []string) bool {
	for _, pat := range patterns {
		if cargoGlobMatch(pat, rel) {
			return true
		}
	}
	return false
}

// cargoExcluded reports whether rel or any of its ancestor directories
// matches an exclude pattern.
func cargoExcluded(rel string, patterns []string) bool {
	for d := cleanCargoGlob(rel); d != "." && d != "/"; d = path.Dir(d) {
		for _, pat := range patterns {
			if cargoGlobMatch(pat, d) {
				return true
			}
		}
	}
	return false
}

// cleanCargoGlob strips leading "./" and trailing "/" and cleans pattern
// for matching workspace-relative paths.
func cleanCargoGlob(pattern string) string {
	p := strings.TrimPrefix(pattern, "./")
	p = strings.TrimSuffix(p, "/")
	return path.Clean(p)
}

// cargoGlobMatch matches a Cargo workspace member/exclude glob pattern
// against a workspace-relative directory path. A "**" segment matches
// zero or more path segments, except a trailing "/**", which requires
// at least one segment (matching Cargo's glob crate). Other segments
// support "*", "?", and "[...]"/"[!...]" character classes.
func cargoGlobMatch(pattern, rel string) bool {
	pats := strings.Split(cleanCargoGlob(pattern), "/")
	segs := strings.Split(cleanCargoGlob(rel), "/")

	m, n := len(pats), len(segs)
	dp := make([][]bool, m+1)
	for i := range dp {
		dp[i] = make([]bool, n+1)
	}
	dp[0][0] = true
	for i := 1; i <= m; i++ {
		if pats[i-1] == "**" && (i != m || m == 1) {
			dp[i][0] = dp[i-1][0]
		}
	}

	for i := 1; i <= m; i++ {
		for j := 1; j <= n; j++ {
			if pats[i-1] == "**" {
				if i == m && m > 1 {
					dp[i][j] = dp[i-1][j-1] || dp[i][j-1]
				} else {
					dp[i][j] = dp[i-1][j] || dp[i][j-1]
				}
			} else if dp[i-1][j-1] && cargoMatchSegment(pats[i-1], segs[j-1]) {
				dp[i][j] = true
			}
		}
	}

	return dp[m][n]
}

// cargoMatchSegment matches a single Cargo glob segment against seg using
// path.Match. It supports "*", "?", "[...]"/"[!...]" character classes
// (including ranges and literal "]", "^", and "-"), and literal "\";
// unclosed or otherwise invalid patterns return false.
func cargoMatchSegment(pat, seg string) bool {
	var b strings.Builder
	for i := 0; i < len(pat); i++ {
		switch c := pat[i]; c {
		case '\\':
			b.WriteString(`\\`)
		case '[':
			j := i + 1
			negated := false
			if j < len(pat) && pat[j] == '!' {
				negated = true
				j++
			}
			// A leading ']' right after '[' or '[!' is a literal member
			// of the class in Cargo's glob crate.
			firstLiteral := false
			if j < len(pat) && pat[j] == ']' {
				firstLiteral = true
				j++
			}
			end := strings.IndexByte(pat[j:], ']')
			if end < 0 {
				return false
			}
			body := pat[j : j+end]
			b.WriteByte('[')
			if negated {
				b.WriteByte('^')
			}
			if firstLiteral {
				b.WriteString(`\]`)
			}
			startsWithCaret := strings.HasPrefix(body, "^")
			if startsWithCaret {
				b.WriteString(`\^`)
				body = body[1:]
			}
			if !firstLiteral && !startsWithCaret && strings.HasPrefix(body, "-") {
				b.WriteString(`\-`)
				body = body[1:]
			}
			trailingDash := strings.HasSuffix(body, "-")
			if trailingDash {
				body = body[:len(body)-1]
			}
			b.WriteString(strings.ReplaceAll(body, `\`, `\\`))
			if trailingDash {
				b.WriteString(`\-`)
			}
			b.WriteByte(']')
			i = j + end
		default:
			b.WriteByte(c)
		}
	}

	ok, err := path.Match(b.String(), seg)
	return err == nil && ok
}

// cargoPackageEdition returns pkg's effective Rust edition, resolving
// edition = { workspace = true } through ws when present.
func cargoPackageEdition(pkg, ws *manifest.CargoManifest) string {
	if pkg.Package == nil {
		return ""
	}
	switch v := pkg.Package.Edition.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		wsFlag, ok := v["workspace"].(bool)
		if !ok || !wsFlag || ws == nil || ws.Workspace == nil || ws.Workspace.Package == nil {
			return ""
		}
		return strings.TrimSpace(ws.Workspace.Package.Edition)
	default:
		return ""
	}
}

// isModernRustEdition reports whether ed is a known Rust edition 2018 or
// newer; edition 2015 and missing/unknown editions are treated as unknown.
func isModernRustEdition(ed string) bool {
	switch ed {
	case "2018", "2021", "2024":
		return true
	default:
		return false
	}
}

// cargoAllowsStdRoot reports whether std/core/alloc paths in from may be
// resolved with edition 2018+ rules: true when no Cargo.toml package
// governs from, or when the nearest package uses a known modern edition
// (2018+). Edition 2015 and invalid/missing editions return false.
func (r *related) cargoAllowsStdRoot(from string) bool {
	pkgDir, pkg := r.nearestCargoPackage(from)
	if pkg == nil {
		return true
	}
	_, ws, _ := r.cargoWorkspaceRoot(pkgDir, pkg)
	return isModernRustEdition(cargoPackageEdition(pkg, ws))
}

// isCargoBuildScript reports whether from is the build script of pkg at
// pkgDir (build.rs by default, [package] build when set, or never when
// build = false).
func isCargoBuildScript(pkgDir string, pkg *manifest.CargoManifest, from string) bool {
	rel, ok := relUnder(pkgDir, from)
	if !ok {
		return false
	}
	if pkg.Package == nil || pkg.Package.Build == nil {
		return rel == "build.rs"
	}
	switch b := pkg.Package.Build.(type) {
	case bool:
		return b && rel == "build.rs"
	case string:
		return rel == cleanCargoGlob(b)
	default:
		return false
	}
}

// cargoReplaceCrate returns the Cargo crate name referenced by a [replace]
// spec key such as "foo:1.0.0", "foo@1.0.0", or "https://...#foo@1.0.0".
func cargoReplaceCrate(spec string) string {
	if _, after, ok := strings.Cut(spec, "#"); ok {
		spec = after
	}
	if i := strings.IndexAny(spec, ":@"); i >= 0 {
		spec = spec[:i]
	}
	return strings.TrimSpace(spec)
}

// cargoCrates returns the crates.io dependencies visible to from, mapping
// the Rust crate identifier (hyphens replaced by underscores) to the
// Cargo.toml crate name (after package = renames). Path, git, alternate
// registry, patched, replaced, workspace-member, self and standard crates
// are excluded, as are edition 2015 packages, invalid unversioned table
// entries, and any identifier with conflicting declarations.
// Build scripts see only build-dependencies; other files see only
// dependencies and dev-dependencies.
func (r *related) cargoCrates(from string) map[string]string {
	pkgDir, pkg := r.nearestCargoPackage(from)
	if pkg == nil {
		return map[string]string{}
	}

	buildScript := isCargoBuildScript(pkgDir, pkg, from)
	cacheKey := pkgDir
	if buildScript {
		cacheKey += "\x00build"
	}

	if r.cargoDeps == nil {
		r.cargoDeps = map[string]map[string]string{}
	}
	if cached, ok := r.cargoDeps[cacheKey]; ok {
		return cached
	}

	wsDir, ws, hasWS := r.cargoWorkspaceRoot(pkgDir, pkg)
	if !isModernRustEdition(cargoPackageEdition(pkg, ws)) {
		empty := map[string]string{}
		r.cargoDeps[cacheKey] = empty
		return empty
	}

	ownNames := map[string]bool{}
	excluded := map[string]bool{}
	if pkg.Package != nil && pkg.Package.Name != "" {
		n := rustCrateIdent(pkg.Package.Name)
		ownNames[n] = true
		excluded[n] = true
	}
	if pkg.Lib != nil && pkg.Lib.Name != "" {
		n := rustCrateIdent(pkg.Lib.Name)
		ownNames[n] = true
		excluded[n] = true
	}
	if hasWS {
		for m := range r.cargoWorkspaceMembers(wsDir, ws) {
			excluded[m] = true
		}
	}

	patched := map[string]bool{}
	markPatches := func(m *manifest.CargoManifest) {
		if m == nil || m.Invalid {
			return
		}
		for key, raw := range m.Patch["crates-io"] {
			d := manifest.ParseCargoDep(raw)
			if !d.OK || d.NonCratesIO {
				patched[rustCrateIdent(key)] = true
				if d.Pkg != "" {
					patched[rustCrateIdent(d.Pkg)] = true
				}
			}
		}
		for spec, raw := range m.Replace {
			d := manifest.ParseCargoDep(raw)
			if !d.OK || d.NonCratesIO {
				if name := cargoReplaceCrate(spec); name != "" {
					patched[rustCrateIdent(name)] = true
				}
				if d.Pkg != "" {
					patched[rustCrateIdent(d.Pkg)] = true
				}
			}
		}
	}
	if hasWS {
		markPatches(ws)
	} else {
		markPatches(pkg)
	}

	out := map[string]string{}
	conflict := map[string]bool{}
	record := func(ident, crateName string, exclude bool) {
		if ident == "" || conflict[ident] {
			return
		}
		if exclude || crateName == "" {
			delete(out, ident)
			conflict[ident] = true
			return
		}
		if prev, seen := out[ident]; seen && prev != crateName {
			delete(out, ident)
			conflict[ident] = true
			return
		}
		out[ident] = crateName
	}

	addSection := func(deps map[string]any) {
		for _, key := range slices.Sorted(maps.Keys(deps)) {
			ident := rustCrateIdent(key)
			d := manifest.ParseCargoDep(deps[key])
			if !d.OK {
				record(ident, "", true)
				continue
			}

			crateName := key
			if d.Pkg != "" {
				crateName = d.Pkg
			}
			nonCratesIO := d.NonCratesIO
			hasVersion := d.HasVersion

			if d.Workspace {
				if !hasWS || ws.Workspace == nil {
					record(ident, "", true)
					continue
				}
				wsKey := key
				if d.Pkg != "" {
					wsKey = d.Pkg
				}
				rawWS, ok := ws.Workspace.Dependencies[wsKey]
				if !ok {
					record(ident, "", true)
					continue
				}
				wd := manifest.ParseCargoDep(rawWS)
				if !wd.OK || wd.Workspace {
					record(ident, "", true)
					continue
				}
				nonCratesIO = nonCratesIO || wd.NonCratesIO
				hasVersion = wd.HasVersion
				if wd.Pkg != "" {
					crateName = wd.Pkg
				} else {
					crateName = wsKey
				}
			}

			normCrate := rustCrateIdent(crateName)
			exclude := nonCratesIO ||
				!hasVersion ||
				rustStdCrates[ident] || rustStdCrates[normCrate] ||
				excluded[normCrate] ||
				(!buildScript && ownNames[ident]) ||
				patched[normCrate]
			record(ident, crateName, exclude)
		}
	}

	if buildScript {
		addSection(pkg.BuildDependencies)
		for _, target := range slices.Sorted(maps.Keys(pkg.Target)) {
			addSection(pkg.Target[target].BuildDependencies)
		}
	} else {
		addSection(pkg.Dependencies)
		addSection(pkg.DevDependencies)
		for _, target := range slices.Sorted(maps.Keys(pkg.Target)) {
			t := pkg.Target[target]
			addSection(t.Dependencies)
			addSection(t.DevDependencies)
		}
	}

	r.cargoDeps[cacheKey] = out
	return out
}

// cargoCrate returns the Cargo.toml crate name for the Rust crate
// identifier ident visible from file from, if it is a crates.io
// dependency.
func (r *related) cargoCrate(from, ident string) (string, bool) {
	if rustStdCrates[ident] {
		return "", false
	}
	name, ok := r.cargoCrates(from)[ident]
	return name, ok
}

// Cargo.lock parsing and dependency-edge resolution.

const (
	cratesIOGitSource    = "registry+https://github.com/rust-lang/crates.io-index"
	cratesIOSparseSource = "sparse+https://index.crates.io/"
)

// isCratesIOSource reports whether source names crates.io's git or sparse index.
func isCratesIOSource(source string) bool {
	return source == cratesIOGitSource || source == cratesIOSparseSource
}

var (
	cargoCrateName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	cargoCrateVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
)

// validCargoCrate reports whether name and version are plain crates.io
// directory components with no path traversal.
func validCargoCrate(name, version string) bool {
	return cargoCrateName.MatchString(name) &&
		cargoCrateVersion.MatchString(version) &&
		!strings.Contains(name, "..") &&
		!strings.Contains(version, "..")
}

// loadCargoLock reads, parses and caches the Cargo.lock at p.
func (l *libraryLookup) loadCargoLock(p string) *manifest.CargoLock {
	if l.cargoLocks == nil {
		l.cargoLocks = map[string]*manifest.CargoLock{}
	}
	if cached, ok := l.cargoLocks[p]; ok {
		return cached
	}
	l.cargoLocks[p] = nil

	src, err := l.r.read(p)
	if err != nil {
		return nil
	}

	var lock manifest.CargoLock
	if err := toml.Unmarshal(src, &lock); err != nil {
		return nil
	}
	lock.ByName = map[string][]*manifest.CargoLockPkg{}
	for i := range lock.Packages {
		pkg := &lock.Packages[i]
		if pkg.Name != "" {
			lock.ByName[pkg.Name] = append(lock.ByName[pkg.Name], pkg)
		}
	}

	l.cargoLocks[p] = &lock
	return &lock
}

// cargoVendored reports whether any .cargo/config.toml or .cargo/config
// between startDir and the repository root (or wsDir when outside), or
// $CARGO_HOME/config.toml or $CARGO_HOME/config, replaces crates-io with
// another source.
func (l *libraryLookup) cargoVendored(startDir, wsDir string) bool {
	dirs := []string{}
	for d := startDir; ; d = path.Dir(d) {
		dirs = append(dirs, d)
		if d == "." || d == "/" {
			break
		}
	}
	if wsDir != "" && !slices.Contains(dirs, wsDir) {
		dirs = append(dirs, wsDir)
	}

	for _, d := range dirs {
		for _, cfg := range []string{".cargo/config", ".cargo/config.toml"} {
			src, err := l.r.read(path.Join(d, cfg))
			if err != nil {
				continue
			}
			if manifest.CargoConfigReplacesCratesIO(src) {
				return true
			}
			break
		}
	}

	if l.cargoHome != "" {
		for _, cfg := range []string{"config", "config.toml"} {
			p := filepath.Join(l.cargoHome, cfg)
			if _, err := os.Lstat(p); err != nil {
				continue
			}
			src, ok := readInside(l.cargoHome, p)
			if !ok || manifest.CargoConfigReplacesCratesIO(src) {
				return true
			}
			break
		}
	}

	return false
}

// cargoLockFor returns the Cargo.lock governing from, the parsed lockfile,
// and the unique local [[package]] entry for from's crate.
func (l *libraryLookup) cargoLockFor(from string) (lockPath string, lock *manifest.CargoLock, rootPkg *manifest.CargoLockPkg) {
	pkgDir, pkg := l.r.nearestCargoPackage(from)
	if pkg == nil || pkg.Package == nil || pkg.Package.Name == "" {
		return "", nil, nil
	}

	wsDir, _, hasWS := l.r.cargoWorkspaceRoot(pkgDir, pkg)
	if l.cargoVendored(pkgDir, wsDir) {
		return "", nil, nil
	}

	if hasWS {
		p := path.Join(wsDir, "Cargo.lock")
		if lk := l.loadCargoLock(p); lk != nil {
			lockPath, lock = p, lk
		}
	} else {
		p := path.Join(pkgDir, "Cargo.lock")
		if lk := l.loadCargoLock(p); lk != nil {
			lockPath, lock = p, lk
		}
	}
	if lock == nil {
		return "", nil, nil
	}

	var locals []*manifest.CargoLockPkg
	for _, p := range lock.ByName[pkg.Package.Name] {
		if p.Source == "" {
			locals = append(locals, p)
		}
	}
	if len(locals) != 1 {
		return "", nil, nil
	}

	return lockPath, lock, locals[0]
}

// resolveCargoLockDep resolves pkgName through parent's dependencies list
// in lock. Returns nil if missing, ambiguous, non-crates.io, or invalid.
func resolveCargoLockDep(lock *manifest.CargoLock, parent *manifest.CargoLockPkg, pkgName string) *manifest.CargoLockPkg {
	if lock == nil || parent == nil || pkgName == "" {
		return nil
	}

	var matched []*manifest.CargoLockPkg
	seen := map[*manifest.CargoLockPkg]bool{}
	cands := lock.ByName[pkgName]
	for _, entry := range parent.Dependencies {
		name, ver, src := manifest.ParseCargoLockDep(entry)
		if name != pkgName {
			continue
		}
		if ver == "" {
			if len(cands) != 1 {
				return nil
			}
			p := cands[0]
			if !seen[p] {
				seen[p] = true
				matched = append(matched, p)
			}
			continue
		}
		var edgeMatches []*manifest.CargoLockPkg
		for _, p := range cands {
			if p.Version == ver && (src == "" || p.Source == src) {
				edgeMatches = append(edgeMatches, p)
			}
		}
		if len(edgeMatches) != 1 {
			return nil
		}
		p := edgeMatches[0]
		if !seen[p] {
			seen[p] = true
			matched = append(matched, p)
		}
	}

	if len(matched) != 1 {
		return nil
	}
	p := matched[0]
	if !isCratesIOSource(p.Source) || !validCargoCrate(p.Name, p.Version) {
		return nil
	}
	return p
}

// cargoPkgChanged reports whether the change adds or re-pins the Cargo crate name.
func (l *libraryLookup) cargoPkgChanged(name string) bool {
	return l.pkgChanged(name) || l.pkgChanged(manifest.PinName(name, true))
}
