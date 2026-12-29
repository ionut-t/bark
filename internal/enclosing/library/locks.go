package library

import (
	"encoding/json"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/diffs"
	"github.com/ionut-t/bark/v2/internal/enclosing/manifest"
	"github.com/ionut-t/bark/v2/internal/enclosing/sets"
	"github.com/ionut-t/bark/v2/internal/hunkheader"
	"github.com/pelletier/go-toml/v2"
)

// Lockfiles: which versions of npm and Python packages the head of the
// change pins. Library code read from node_modules or a Python
// environment is shown only for a version the nearest lockfile pins: what
// is installed may be another commit's.

// npmLockfiles and pyLockfiles are the lockfiles looked for, in order, in
// each directory from a file's up to the repository's root. Python's
// requirements files come after them (see requirementsFiles).
var (
	npmLockfiles = []string{"npm-shrinkwrap.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock"}
	pyLockfiles  = []string{"uv.lock", "poetry.lock", "pdm.lock", "Pipfile.lock"}
)

// dependencyFiles are the files whose added lines name packages the change
// adds or re-pins: lockfiles and manifests, and requirements files (see
// isRequirements).
var dependencyFiles = sets.Of(append(append([]string{"package.json", "pyproject.toml", "Pipfile", "setup.cfg", "setup.py", "Cargo.toml", "Cargo.lock"}, npmLockfiles...), pyLockfiles...)...)

// jsonDependencyFiles are the dependency files that are JSON (bun.lock's
// with trailing commas).
var jsonDependencyFiles = sets.Of("package.json", "package-lock.json", "npm-shrinkwrap.json", "bun.lock", "Pipfile.lock")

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
		if _, inLock := manifest.RelUnder(lockDir, installRel); !inLock {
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
			if relStart, startInLock := manifest.RelUnder(lockDir, startDir); startInLock {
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
			if relStart, inLock := manifest.RelUnder(lockDir, startDir); inLock {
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

// pinVersions returns the versions the lockfile nearest above the file
// from pins name at: an npm package's, or a Python distribution's when
// python. None without a lockfile, or for a name it doesn't pin; "" is one
// that can't be told (see manifest.Pins).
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
		for _, p := range l.r.GrepFold(w, []string{"*requirements*.txt"}) {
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

	src, err := l.r.Read(p)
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
	case isPyTOMLLock(p):
		if l.lockOffIndex == nil {
			l.lockOffIndex = map[string]map[string]bool{}
		}
		l.lockOffIndex[p] = manifest.TOMLLockPins(src, ps, hs)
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

// requirementName is the package name a Python requirement starts with.
var requirementName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*`)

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
// it moves or copies (the pins now govern other files), or only the packages
// a Python TOML lockfile pins. It errs towards more: a package wrongly in it
// only loses its doc comments. The files isDecodedDependencyFile names are
// decoded on both sides instead, and the entries that differ marked. known
// is false when a dependency file the diff changes can't be read on its new
// side (or, for a decoded one, its old side), doesn't hold the lines the
// diff adds, or is binary to git: any package may be re-pinned then.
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

	if slices.ContainsFunc(diffs.BinaryFiles(diff), isDependencyFile) {
		known = false
	}

	// A plain diff (diff -u) has the lines of a decoded file, but no section
	// to rebuild its old side from.
	decoded := map[string]bool{}
	sections := decodedDiffSections(diff)
	for _, sec := range sections {
		decoded[sec.oldPath], decoded[sec.newPath] = true, true
	}

	for p, lines := range diffs.AddedLines(diff) {
		if isDecodedDependencyFile(p) {
			known = known && decoded[p]
			continue
		}
		if !isDependencyFile(p) {
			continue
		}

		src, err := l.r.Read(p)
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
		if isDecodedDependencyFile(p) {
			known = known && decoded[p]
			continue
		}
		if !isDependencyFile(p) {
			continue
		}

		for _, line := range lines {
			markWords(line)
		}
	}

	for _, sec := range sections {
		var oldSrc, newSrc []byte
		var ok bool
		filePath := sec.newPath
		if !isDecodedDependencyFile(filePath) {
			filePath = sec.oldPath
		}

		// The new side of a copy or a move is read whole below. What only
		// the old side of a moved Python lockfile pinned is compared here.
		if sec.isCopy || sec.isRename && isCargoDependencyFile(filePath) {
			continue
		}

		switch {
		case sec.isDeleted:
			if len(sec.hunks) != 1 || sec.hunks[0].oldStart != 1 || sec.hunks[0].newStart != 0 || sec.hunks[0].newCount != 0 {
				known = false
				continue
			}
			oldSrc, ok = reverseApplyHunks(nil, sec.hunks)
		case sec.isNew:
			src, err := l.r.Read(sec.newPath)
			if err != nil {
				known = false
				continue
			}
			newSrc = src
			ok = true
		default:
			src, err := l.r.Read(sec.newPath)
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
		switch {
		case isPyTOMLLock(filePath):
			names, ok = pyLockChanged(oldSrc, newSrc)
		case path.Base(filePath) == "Cargo.lock":
			names, ok = cargoLockChanged(oldSrc, newSrc)
		default:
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

	for _, mv := range diffs.MovedFiles(diff) {
		// A copy leaves its source in place.
		if !isDependencyFile(mv.To) && (mv.Copy || !isDependencyFile(mv.From)) {
			continue
		}
		src, err := l.repo.NewSideFile(l.ctx, mv.To)
		if err != nil {
			known = false
			continue
		}

		if isPyTOMLLock(mv.To) || isPyTOMLLock(mv.From) {
			pkgs, _, ok := pyLockPackages(src)
			if !ok {
				known = false
				continue
			}
			for name := range pkgs {
				mark(name)
			}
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
			file = strings.TrimPrefix(diffs.NewFilePath("+++ "+strings.TrimPrefix(l, "--- ")), "a/")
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
			if p := strings.TrimPrefix(diffs.NewFilePath("+++ "+strings.TrimPrefix(l, "--- ")), "a/"); p != "" {
				out = append(out, p)
			}
			deleted = false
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
// innermost lockfile entry it is in, nil for none, in one pass: a
// requirements file's requirement a continued line is part of; a JSON
// file's enclosing keys, by its brackets (a Pipfile.lock hash is in
// "hashes", in its package's key); else the lines a line is nested in by
// indentation, each above and indented less than the one before. The files
// isDecodedDependencyFile names are handled by decode-and-compare in
// changedPackages.
func entryChains(p string, lines []string) []*entry {
	switch base := path.Base(p); {
	case isRequirements(p):
		return requirementChains(lines)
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

// isPyTOMLLock reports whether p is a Python lockfile written in TOML.
func isPyTOMLLock(p string) bool {
	base := path.Base(p)
	return base == "uv.lock" || base == "poetry.lock" || base == "pdm.lock"
}

// isDecodedDependencyFile reports whether changedPackages decodes both
// sides of p and compares them, rather than reading the lines changed.
func isDecodedDependencyFile(p string) bool {
	return isCargoDependencyFile(p) || isPyTOMLLock(p)
}

type decodedDiffSection struct {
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

// newDiffHunk returns the hunk that header line l starts. One that doesn't
// parse, or with a number out of range, gets counts of -1, which
// reverseApplyHunks refuses: what the diff changes is then unknown.
func newDiffHunk(l string) *diffHunk {
	h, ok := hunkheader.Parse(l)
	if !ok || h.Overflow {
		return &diffHunk{oldCount: -1, newCount: -1}
	}

	return &diffHunk{
		oldStart: h.OldStart,
		oldCount: h.OldCount,
		newStart: h.NewStart,
		newCount: h.NewCount,
	}
}

func decodedDiffSections(diff string) []decodedDiffSection {
	var sections []decodedDiffSection
	var cur *decodedDiffSection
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
		if cur != nil && (isDecodedDependencyFile(cur.newPath) || isDecodedDependencyFile(cur.oldPath)) {
			sections = append(sections, *cur)
		}
		cur = nil
		inHunk = false
	}

	for l := range strings.SplitSeq(diff, "\n") {
		if strings.HasPrefix(l, "diff --git ") {
			flushSection()
			cur = &decodedDiffSection{}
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
					cur.oldPath = strings.TrimPrefix(diffs.NewFilePath("+++ "+raw), "a/")
				}
			case strings.HasPrefix(l, "+++ "):
				raw := strings.TrimPrefix(l, "+++ ")
				if raw == "/dev/null" {
					cur.isDeleted = true
				} else {
					cur.newPath = diffs.NewFilePath(l)
				}
			case strings.HasPrefix(l, "@@ "):
				inHunk = true
				curHunk = newDiffHunk(l)
			}
			continue
		}
		if strings.HasPrefix(l, "@@ ") {
			flushHunk()
			curHunk = newDiffHunk(l)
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

	for _, name := range changedKeys(oldPkgs, newPkgs) {
		add(name)
	}

	for _, owner := range changedKeys(oldEdges, newEdges) {
		markEdgeDiff(owner)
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

// pyLockChanged returns the names of the packages whose entries differ
// between the two sides of a uv.lock, poetry.lock or pdm.lock, and of the
// dependencies its entries list differently (see pyLockDepsChanged): it may
// now take another of the versions locked. false if a side can't be read.
func pyLockChanged(oldSrc, newSrc []byte) ([]string, bool) {
	oldPkgs, oldDeps, ok := pyLockPackages(oldSrc)
	if !ok {
		return nil, false
	}
	newPkgs, newDeps, ok := pyLockPackages(newSrc)
	if !ok {
		return nil, false
	}

	names := changedKeys(oldPkgs, newPkgs)
	for owner, entries := range newDeps {
		names = append(names, pyLockDepsChanged(oldDeps[owner], entries)...)
	}
	return names, true
}

// pyLockDepsChanged returns the dependencies that a package's entries list
// differently on the two sides. An entry is compared with the same one on
// the other side, and those left on both, such as a bumped version's, with
// each other. An entry only added or only removed changes none. Several
// bumped at once are compared together: which replaces which isn't known,
// so dependencies that swap between them go unnoticed.
func pyLockDepsChanged(oldEntries, newEntries map[string]pyLockDeps) []string {
	var names []string
	oldRest, newRest := pyLockDeps{}, pyLockDeps{}
	bumpedFrom, bumpedTo := false, false

	for entry, deps := range newEntries {
		if old, exists := oldEntries[entry]; exists {
			names = append(names, changedKeys(old, deps)...)
			continue
		}
		bumpedTo = true
		newRest.merge(deps)
	}
	for entry, deps := range oldEntries {
		if _, exists := newEntries[entry]; !exists {
			bumpedFrom = true
			oldRest.merge(deps)
		}
	}

	if bumpedFrom && bumpedTo {
		names = append(names, changedKeys(oldRest, newRest)...)
	}
	return names
}

// pyLockDeps is what a lockfile's entry says of its dependencies, as JSON,
// by their names.
type pyLockDeps map[string]map[string]bool

func (d pyLockDeps) merge(other pyLockDeps) {
	for name, set := range other {
		if d[name] == nil {
			d[name] = map[string]bool{}
		}
		maps.Copy(d[name], set)
	}
}

// changedKeys returns the keys whose sets differ between a and b.
func changedKeys[K comparable](a, b map[K]map[string]bool) []K {
	var out []K
	for k, set := range b {
		if !maps.Equal(a[k], set) {
			out = append(out, k)
		}
	}
	for k := range a {
		if _, exists := b[k]; !exists {
			out = append(out, k)
		}
	}
	return out
}

// pyLockPackages decodes a Python TOML lockfile: each package's entries,
// as JSON, by its name, and the dependencies each entry lists, by the
// package's name and then what tells its entries apart (version, source and
// PDM's extras); "" is the project itself, for uv's [manifest] and Poetry's
// [extras]. The files older Poetry and PDM lockfiles list by package under
// [metadata.files] count as entries. The rest of the metadata, such as
// Poetry's content-hash, is no package's.
func pyLockPackages(src []byte) (pkgs map[string]map[string]bool, deps map[string]map[string]pyLockDeps, ok bool) {
	var doc struct {
		Package  []map[string]any `toml:"package"`
		Manifest map[string]any   `toml:"manifest"`
		Extras   map[string]any   `toml:"extras"`
		Metadata struct {
			Files map[string]any `toml:"files"`
		} `toml:"metadata"`
	}
	if err := toml.Unmarshal(src, &doc); err != nil {
		return nil, nil, false
	}

	pkgs = map[string]map[string]bool{}
	deps = map[string]map[string]pyLockDeps{}
	add := func(sets map[string]map[string]bool, name string, v any) bool {
		b, err := json.Marshal(v)
		if err != nil {
			return false
		}
		if sets[name] == nil {
			sets[name] = map[string]bool{}
		}
		sets[name][string(b)] = true
		return true
	}
	addDeps := func(owner, entry string, m map[string]any) bool {
		if deps[owner] == nil {
			deps[owner] = map[string]pyLockDeps{}
		}
		if deps[owner][entry] == nil {
			deps[owner][entry] = pyLockDeps{}
		}
		for _, dep := range pyLockDependencies(m) {
			if !add(deps[owner][entry], dep.name, dep) {
				return false
			}
		}
		return true
	}

	if !addDeps("", "", doc.Manifest) || !addDeps("", "", map[string]any{"extras": doc.Extras}) {
		return nil, nil, false
	}

	for _, m := range doc.Package {
		name, _ := m["name"].(string)
		// PDM locks a package once more for the extras asked of it, a list.
		// Poetry's extras are a table of what the package offers.
		extras, _ := m["extras"].([]any)
		entry, err := json.Marshal([]any{m["version"], m["source"], extras})
		if err != nil || name == "" || !add(pkgs, name, m) || !addDeps(name, string(entry), m) {
			return nil, nil, false
		}
	}

	for key, files := range doc.Metadata.Files {
		// PDM's keys are "name version".
		name, _, _ := strings.Cut(key, " ")
		if !add(pkgs, name, files) {
			return nil, nil, false
		}
	}
	return pkgs, deps, true
}

// pyLockDep is a dependency a lockfile's table lists: the key it is under,
// the extra or group if that key has them, and what is said of it.
type pyLockDep struct {
	name  string
	Key   string
	Group string
	Spec  any
}

// pyLockDepLists and pyLockDepGroups are the keys of a package's entry, or
// of uv's [manifest], that list dependencies, and that list them by extra
// or group.
var (
	pyLockDepLists  = []string{"dependencies", "requirements", "constraints", "overrides", "build-constraints", "dependency-metadata"}
	pyLockDepGroups = []string{"optional-dependencies", "dev-dependencies", "dependency-groups", "extras"}
)

// pyLockDependencies returns the dependencies the table m of a lockfile
// lists.
func pyLockDependencies(m map[string]any) []pyLockDep {
	var out []pyLockDep
	addList := func(key, group string, raw any) {
		list, _ := raw.([]any)
		for _, item := range list {
			name := ""
			switch dep := item.(type) {
			case string:
				// "idna>=2.5" (PDM), "PySocks (>=1.5.6)" (Poetry's extras).
				name = requirementName.FindString(dep)
			case map[string]any:
				name, _ = dep["name"].(string)
			}
			if name != "" {
				out = append(out, pyLockDep{name: name, Key: key, Group: group, Spec: item})
			}
		}
	}

	for _, key := range pyLockDepLists {
		// Poetry's dependencies are a table, by name.
		if byName, ok := m[key].(map[string]any); ok {
			for name, spec := range byName {
				out = append(out, pyLockDep{name: name, Key: key, Spec: spec})
			}
			continue
		}
		addList(key, "", m[key])
	}

	for _, key := range pyLockDepGroups {
		groups, _ := m[key].(map[string]any)
		for group, list := range groups {
			addList(key, group, list)
		}
	}
	return out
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

	src, err := l.r.Read(p)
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
			src, err := l.r.Read(path.Join(d, cfg))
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
	pkgDir, pkg := l.r.Cargo().NearestPackage(from)
	if pkg == nil || pkg.Package == nil || pkg.Package.Name == "" {
		return "", nil, nil
	}

	wsDir, _, hasWS := l.r.Cargo().WorkspaceRoot(pkgDir, pkg)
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
