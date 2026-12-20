#!/usr/bin/env bash
# Installs, for the bark-review action's library-code input, the npm,
# Python and Rust packages the review looked for and didn't find
# installed: Bark lists them as "npm name@version hash…",
# "pypi name==version hash…" and "crate name@version sha256:<checksum>",
# at the version the change's lockfile pins, with the hashes it records,
# and this fetches each one alone, from the public registries, into the
# checkout's node_modules and .venv, and into
# $CARGO_HOME/registry/src/index.crates.io-bark, where the review reads
# them.
#
# What's fetched must match a hash from the lockfile: a public package by
# the name of a private one isn't the one locked.
#   - sha512-…: npm's integrity, of the tarball npm pack fetches.
#   - yarn:<checksum> (yarn 2 on): of yarn's own zip of the package. The
#     yarn release package.json's packageManager names, from npm, fetches
#     the packages into an empty project of its own whose lockfile holds
#     them alone, with those checksums and no dependencies: yarn fetches
#     nothing else, and refuses a zip that doesn't match. A zip whose
#     sha512 is the checksum is unpacked.
#   - sha256:…: a Python file's, which pip checks (--require-hashes), or
#     a Rust crate's, checked before unpacking (never fetched without one).
# A package without one is installed only with BARK_LIBRARY_WITHOUT_HASHES
# set to true: the project says its packages all come from the public
# registries.
#
# Only fetches: npm pack downloads a tarball and runs nothing, yarn runs no
# package's scripts, and pip installs wheels only (--only-binary), so no
# setup.py runs, and no dependencies (--no-deps). pip runs from an
# environment of its own and installs into .venv (--prefix): .venv's
# python never starts, so no .pth file a wheel puts there runs. All run outside the
# checkout, with no environment but PATH, so no token, the repository's
# .npmrc, .yarnrc.yml or pip settings, the system's pip config or npm
# registries, or modules of the checkout have a say. A package reached through another (a re-export, a stub) is listed
# once that one is installed, so Bark is asked again, up to three times.
#
# A package over BARK_LIBRARY_MAX_SIZE MB (200 by default, 0 for no cap)
# is left out, by the size the registry gives for it before it's fetched
# (npm's tarball; the wheel pip would pick, among those the hashes allow),
# and by the file's once it is, which holds one whose size wasn't told. One
# that unpacks to over ten times the cap is left out before it's unpacked,
# or, an npm tarball whose files come out larger than its stream (sparse
# entries, hard links), once unpacked, before it's placed.
#
# Never fails the job: library code is optional context.
#
# Needs GH_TOKEN, PR_NUMBER and RUNNER_TEMP; BARK_WITH_CONTEXT,
# BARK_LIBRARY_WITHOUT_HASHES and BARK_LIBRARY_MAX_SIZE optional.
set -uo pipefail

root=$PWD
workdir=$(mktemp -d "${RUNNER_TEMP:-/tmp}/bark-packages.XXXXXX")
# Removed on exit, its directories opened first: a package's read-only
# one would keep what's in it.
trap 'chmod -R u+rwX "$workdir" 2>/dev/null; rm -rf "$workdir"' EXIT
mkdir -p "$workdir/home"
: >"$workdir/user.npmrc"
: >"$workdir/global.npmrc"
unhashed=${BARK_LIBRARY_WITHOUT_HASHES:-false}
max_mb=${BARK_LIBRARY_MAX_SIZE:-200}
# Read in base 10 (08 isn't octal); leading zeros aside, up to nine digits
# (999999999 MB): the unpacked bound below, ten times the cap in bytes,
# then still fits the shell's 64-bit arithmetic.
if [[ $max_mb =~ ^0*([0-9]{1,9})$ ]]; then
  max_mb=$((10#${BASH_REMATCH[1]}))
else
  echo "bark: library code: library-code-max-size is $max_mb, not a whole number of MB up to 999999999; using 200" >&2
  max_mb=200
fi
max_bytes=$((max_mb * 1048576))
unpack_bytes=$((max_bytes * 10))
venv="$root/.venv"
cargo_home=${CARGO_HOME:-${HOME:+$HOME/.cargo}}
# A .venv already there is left alone: its python could be the change's.
made_venv=false
made_pip=false
[ -e "$venv" ] || [ -L "$venv" ] && venv_taken=true || venv_taken=false

# clean_in runs a command in a directory with no environment but PATH and
# a home of its own; clean runs it in the work directory. PIP_CONFIG_FILE
# is the one variable pip reads under --isolated: /dev/null has it read no
# config file, the system's (/etc/pip.conf) included.
clean_in() {
  local dir=$1
  shift
  (cd "$dir" && env -i PATH="$PATH" HOME="$workdir/home" LANG=C.UTF-8 PIP_CONFIG_FILE=/dev/null "$@")
}
clean() { clean_in "$workdir" "$@"; }

# digest prints the files' digests (encoding hex or base64), one
# "digest path" a line.
digest() {
  local encoding=$1
  shift
  clean node -e 'const [enc, ...files] = process.argv.slice(1); for (const f of files) console.log(require("crypto").createHash("sha512").update(require("fs").readFileSync(f)).digest(enc) + " " + f)' "$encoding" "$@" 2>/dev/null
}

# npm_flags are npm pack's: the public registry, no config files but
# empty ones, no scripts.
npm_flags=(--registry=https://registry.npmjs.org/ "--userconfig=$workdir/user.npmrc" "--globalconfig=$workdir/global.npmrc" --ignore-scripts)

# npm_pack fetches the npm package spec (name@version) into dir with npm
# pack, from the public registry, a scoped one too: npm's builtin npmrc,
# in its own install directory, which no flag replaces, can name another
# registry for a scope, and that wins over --registry.
npm_pack() {
  local spec=$1 dir=$2 flags=("${npm_flags[@]}")
  [[ $spec == @*/* ]] && flags+=("--${spec%%/*}:registry=https://registry.npmjs.org/")
  clean npm pack "$spec" "${flags[@]}" --pack-destination "$dir"
}

# dest_base prints the verified checkout directory for dest ("." or a
# repository-relative path with no symlinks along it); fails if dest isn't
# a real existing directory inside $root.
dest_base() {
  local dest=$1 cur="$root" seg
  [ "$dest" = . ] && { printf '%s\n' "$root"; return 0; }
  case "/$dest/" in
  *//* | */./* | */../*) return 1 ;;
  esac
  local segs=()
  IFS=/ read -r -a segs <<<"$dest"
  for seg in "${segs[@]}"; do
    [ -n "$seg" ] || return 1
    cur="$cur/$seg"
    [ -d "$cur" ] && [ ! -L "$cur" ] || return 1
  done
  printf '%s\n' "$cur"
}

# placeable reports whether the package name can go into dest's
# node_modules: not when a link (the change's) is in the way, or it is
# there.
placeable() {
  local name=$1 dest=${2:-.} base target
  base=$(dest_base "$dest") || return 1
  target="$base/node_modules/$name"
  ! { [ -L "$base/node_modules" ] || { [[ $name == @*/* ]] && [ -L "$base/node_modules/${name%%/*}" ]; } || [ -e "$target" ] || [ -L "$target" ]; }
}

# drop_links removes the links in dir, making its directories writable first
# (a package's read-only one would keep them), and reports whether none
# is left.
drop_links() {
  chmod -R u+rwX "$1" 2>/dev/null
  find "$1" -type l -delete 2>/dev/null
  [ -z "$(find "$1" -type l -print 2>/dev/null | head -n 1)" ]
}

# place moves the package directory dir into dest's node_modules as name,
# its links removed, if it can go there.
place() {
  local name=$1 dir=$2 dest=${3:-.} base target
  placeable "$name" "$dest" || return 0
  base=$(dest_base "$dest") || return 0
  target="$base/node_modules/$name"
  if ! drop_links "$dir"; then
    echo "bark: library code: $name: couldn't remove its links; left out" >&2
    return 0
  fi
  mkdir -p "$(dirname "$target")" && mv "$dir" "$target"
}

# unpacks_within reports whether what, whose unpacked bytes the command
# given streams, unpacks to no more than ten times library-code-max-size,
# saying so when it doesn't. It reads no further than that.
unpacks_within() {
  local what=$1 n
  shift
  [ "$max_bytes" -eq 0 ] && return 0
  n=$("$@" 2>/dev/null | head -c $((unpack_bytes + 1)) | wc -c | tr -d ' ')
  if [ "${n:-0}" -le "$unpack_bytes" ]; then
    return 0
  fi
  echo "bark: library code: $what left out: it unpacks to over ten times library-code-max-size ($max_mb MB)" >&2
  return 1
}

# file_sizes prints the size of each file in dir, one a line, from its
# metadata: never a name, nor a file's bytes read. Fails when a directory
# can't be read.
file_sizes() {
  if find "$1" -maxdepth 0 -printf '' 2>/dev/null; then
    find "$1" -type f -printf '%s\n'
  else
    find "$1" -type f -exec stat -f %z {} +
  fi
}

# unpacked_within reports, as unpacks_within does, for what unpacked into
# dir: by the size of each file, not the bytes the archive streams, which
# a sparse entry or a hard link (another name to read for a file stored
# once) makes larger. Directories the archive left unreadable are opened
# first, as place does; one that still can't be measured is left out.
unpacked_within() {
  local what=$1 dir=$2 n
  [ "$max_bytes" -eq 0 ] && return 0
  chmod -R u+rwX "$dir" 2>/dev/null
  # Past 18 digits, test can't compare the sum.
  if n=$(file_sizes "$dir" 2>/dev/null | awk '{ n += $1 } END { printf "%.0f", n }') &&
    [[ $n =~ ^[0-9]{1,18}$ ]] && [ "$n" -le "$unpack_bytes" ]; then
    return 0
  fi
  echo "bark: library code: $what left out: it unpacks to over ten times library-code-max-size ($max_mb MB), or couldn't be measured" >&2
  return 1
}

# npm_size prints the size in bytes of the npm package name's tarball at
# version, as the registry gives it (else its unpacked size); nothing when
# it can't tell, or the registry doesn't answer within 30 seconds a fetch.
npm_size() {
  command -v node >/dev/null 2>&1 || return 0
  clean node -e '
    const [name, version] = process.argv.slice(2); // after "size"
    (async () => {
      const r = await fetch("https://registry.npmjs.org/" + name.replace("/", "%2f") + "/" + version, { signal: AbortSignal.timeout(30000) });
      if (!r.ok) return;
      const dist = (await r.json()).dist || {};
      const tarball = dist.tarball || "";
      if (!tarball.startsWith("https://registry.npmjs.org/")) return;
      // The registry sends no length for HEAD: its first byte says the size.
      const t = await fetch(tarball, { headers: { Range: "bytes=0-0" }, signal: AbortSignal.timeout(30000) });
      const n = ((t.headers.get("content-range") || "").match(/\/([0-9]+)$/) || [])[1] || String(dist.unpackedSize || "");
      await t.body?.cancel();
      if (/^[0-9]+$/.test(n)) process.stdout.write(n);
    })().catch(() => {});' size "$1" "$2" 2>/dev/null
}

# pypi_size prints the size in bytes of the wheel pip would pick for the
# distribution name at version, among those with the sha256 hashes given,
# if any: of those with tags pip supports (its TargetPython's) and a
# requires-python it meets, the best as pip ranks them (not yanked first,
# then the best-ranked of its tags, then the highest build number). From
# PyPI's files for that version; from its Simple index (JSON, which pip
# asks for) when they tell nothing (no release by that spelling of the
# version) or two equals differ in size: pip reads that index, and its
# resolver tries the last it lists of equals. Nothing when it can't tell,
# or no size is given. Runs on pip's environment, made first: its pip
# downloads.
pypi_size() {
  clean "$workdir/pip/bin/python" -I -c '
import json, sys, urllib.request
name, version, *hashes = sys.argv[2:]  # after "size"
def get(url, accept=None):
    req = urllib.request.Request(url, headers={"Accept": accept} if accept else {})
    with urllib.request.urlopen(req, timeout=30) as r:
        return json.load(r)
try:
    from pip._internal.models.target_python import TargetPython
    from pip._vendor.packaging.specifiers import SpecifierSet
    from pip._vendor.packaging.utils import canonicalize_name, parse_wheel_filename
    from pip._vendor.packaging.version import Version
    target = TargetPython()
    tags = target.get_sorted_tags() if hasattr(target, "get_sorted_tags") else target.get_tags()
except Exception:
    sys.exit()
rank = {}
for i, tag in enumerate(tags):
    rank.setdefault(tag, i)
python = Version("%d.%d.%d" % sys.version_info[:3])
pin = SpecifierSet("==" + version)

# best returns the files pip ranks first, all equal, as (key, place,
# size), place being the position in files; digests and requires
# name the sha256 and requires-python fields, which the JSON API and the
# Simple index spell apart.
def best(files, digests, requires):
    candidates = []
    for place, f in enumerate(files):
        try:
            if not f["filename"].endswith(".whl") or (hashes and "sha256:" + f[digests]["sha256"] not in hashes):
                continue
            wheel_name, wheel_version, build, wheel_tags = parse_wheel_filename(f["filename"])
            if canonicalize_name(wheel_name) != canonicalize_name(name) or not pin.contains(wheel_version, prereleases=True):
                continue
        except Exception:
            continue
        try:
            # pip ignores a requires-python it cannot parse.
            if f.get(requires) and not SpecifierSet(f[requires]).contains(python, prereleases=True):
                continue
        except Exception:
            pass
        ranks = [rank[t] for t in wheel_tags if t in rank]
        if ranks:
            candidates.append(((not f.get("yanked"), wheel_version, -min(ranks), build), place, f.get("size")))
    top = max((key for key, _, _ in candidates), default=None)
    return [c for c in candidates if c[0] == top]

def simple():
    files = get(f"https://pypi.org/simple/{name}/", "application/vnd.pypi.simple.v1+json").get("files", [])
    tied = best(files, "hashes", "requires-python")
    return max(tied, key=lambda c: c[1]) if tied else None

try:
    tied = best(get(f"https://pypi.org/pypi/{name}/{version}/json").get("urls", []), "digests", "requires_python")
except Exception:
    tied = []
try:
    pick = tied[0] if tied and len({repr(c[2]) for c in tied}) == 1 else simple()
except Exception:
    sys.exit()
if pick and type(pick[2]) is int:
    print(pick[2])' size "$@" 2>/dev/null
}

# within_cap reports whether a package of size bytes (unknown: "") is
# within library-code-max-size, saying so when it isn't.
within_cap() {
  local what=$1 size=$2
  if [ "$max_bytes" -eq 0 ] || ! [[ $size =~ ^[0-9]+$ ]] || [ "$size" -le "$max_bytes" ]; then
    return 0
  fi
  echo "bark: library code: $what ($((size / 1048576)) MB) left out: over library-code-max-size ($max_mb MB)" >&2
  return 1
}

# npm_install fetches the package name at version with npm pack into
# dest's node_modules, if its tarball has one of the integrities given
# after them; with none given, unchecked.
npm_install() {
  local dest=$1 name=$2 version=$3 dir tgz
  shift 3
  placeable "$name" "$dest" || return 0

  dir=$(mktemp -d "$workdir/npm.XXXXXX")
  if ! npm_pack "$name@$version" "$dir" >/dev/null 2>"$dir.err"; then
    echo "bark: library code: couldn't fetch $name@$version; the review goes on without it" >&2
    return 0
  fi
  tgz=$(find "$dir" -maxdepth 1 -name '*.tgz' | head -n 1)
  if [ -z "$tgz" ]; then
    echo "bark: library code: $name@$version: no tarball; left out" >&2
    return 0
  fi
  within_cap "$name@$version" "$(wc -c <"$tgz" | tr -d ' ')" || return 0
  if [ $# -gt 0 ]; then
    local got
    got=$(digest base64 "$tgz" | cut -d' ' -f1)
    if [ -z "$got" ] || ! printf '%s\n' "$@" | grep -qxF -- "sha512-$got"; then
      echo "bark: library code: $name@$version doesn't match the lockfile's integrity; left out" >&2
      return 0
    fi
  fi

  unpacks_within "$name@$version" gzip -dc "$tgz" || return 0
  mkdir "$dir/x"
  if ! tar -xzf "$tgz" -C "$dir/x" --no-same-owner --no-same-permissions 2>/dev/null; then
    echo "bark: library code: $name@$version: couldn't unpack it; left out" >&2
    return 0
  fi
  unpacked_within "$name@$version" "$dir/x" || return 0
  local top
  top=$(find "$dir/x" -mindepth 1 -maxdepth 1 -type d)
  if [ "$(printf '%s\n' "$top" | grep -c .)" -ne 1 ]; then
    echo "bark: library code: $name@$version: not one package directory in it; left out" >&2
    return 0
  fi
  place "$name" "$top" "$dest"
}

# yarn_version prints the yarn release (x.y.z, or a prerelease) that the
# project in the checkout directory dir uses, as corepack finds it, an
# exact version as npm semver reads one (a v prefix, build metadata,
# spaces around; numbers up to 2^53-1, at most 256 characters): the
# top-level packageManager of the nearest package.json that sets one, from
# dir up to the checkout's root; when none does, devEngines.packageManager
# of the topmost package.json, if it names yarn at an exact version (a
# range corepack resolves online). A package.json that isn't a JSON object
# stops the search, as it stops corepack. Nothing when what's found names
# no yarn release.
yarn_version() {
  local dir=$1 manifest found top=""
  while :; do
    manifest="$dir/package.json"
    if [ -f "$manifest" ] && [ ! -L "$manifest" ]; then
      found=$(clean node -e '
// yarn names yarn at version v, as npm semver takes it: up to 256
// characters, spaces around left out; none with a NUL, which the shell
// would drop.
const yarn = (v) => (v.length <= 256 && !v.includes("\0") ? "yarn@" + v.trim() : "");
let d;
try { d = JSON.parse(require("fs").readFileSync(process.argv[2], "utf8")); } catch { d = null; }
if (typeof d !== "object" || d === null) process.stdout.write("stop:");
else if (d.packageManager) {
  const pm = d.packageManager;
  process.stdout.write("stop:" + (typeof pm === "string" && pm.startsWith("yarn@") ? yarn(pm.slice(5)) : ""));
} else {
  const e = d.devEngines && d.devEngines.packageManager;
  const ok = e && typeof e === "object" && !Array.isArray(e) && e.name === "yarn" && typeof e.version === "string";
  process.stdout.write("dev:" + (ok ? yarn(e.version) : ""));
}' manifest "$manifest" 2>/dev/null)
      if [[ $found == stop:* ]]; then
        top=${found#stop:}
        break
      fi
      top=${found#dev:}
    fi
    [ "$dir" = "$root" ] && break
    dir=$(dirname "$dir")
  done
  local n='(0|[1-9][0-9]*)' id='(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)'
  [[ $top =~ ^yarn@v?($n\.$n\.$n(-$id(\.$id)*)?)(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$ ]] || return 0
  local release=${BASH_REMATCH[1]} part
  # Major, minor and patch at most Number.MAX_SAFE_INTEGER, as npm semver
  # has them (it keeps larger prerelease numbers as strings): 16 digits at
  # most, which the shell's arithmetic holds.
  for part in ${BASH_REMATCH[2]} ${BASH_REMATCH[3]} ${BASH_REMATCH[4]}; do
    if [ ${#part} -gt 16 ] || [ "$part" -gt 9007199254740991 ]; then
      return 0
    fi
  done
  printf '%s\n' "$release"
}

# yarn_release sets yarn_js to the path of yarn.js of the yarn release
# version, fetched from npm once, and yarn_lock_version to the lockfile
# version that release writes, from installing an empty project (no
# network); both to none when either can't be told. It runs in this shell,
# not $(…), so each release is fetched once for every pass and project.
yarn_releases=() # "version lockfile-version path", or "version none none"
yarn_js=none
yarn_lock_version=none
yarn_release() {
  local version=$1 known dir probe
  yarn_js=none
  yarn_lock_version=none
  [ -n "$version" ] || return 0
  for known in ${yarn_releases[@]+"${yarn_releases[@]}"}; do
    if [ "${known%% *}" = "$version" ]; then
      known=${known#* }
      yarn_lock_version=${known%% *}
      yarn_js=${known#* }
      return 0
    fi
  done
  dir=$(mktemp -d "$workdir/yarn.XXXXXX")
  if npm_pack "@yarnpkg/cli-dist@$version" "$dir" >/dev/null 2>&1 &&
    tar -xzf "$dir"/*.tgz -C "$dir" --no-same-owner 2>/dev/null && [ -f "$dir/package/bin/yarn.js" ]; then
    probe=$(mktemp -d "$workdir/probe.XXXXXX")
    printf '{"name": "bark-probe", "private": true}\n' >"$probe/package.json"
    : >"$probe/yarn.lock"
    yarn_settings "$probe"
    clean_in "$probe" node "$dir/package/bin/yarn.js" install --mode=skip-build >/dev/null 2>&1
    yarn_lock_version=$(sed -n '1,20s/^  version: \([0-9][0-9]*\)$/\1/p' "$probe/yarn.lock" 2>/dev/null | head -n 1)
    if [ -n "$yarn_lock_version" ]; then
      yarn_js="$dir/package/bin/yarn.js"
    else
      yarn_lock_version=none
    fi
  fi
  yarn_releases+=("$version $yarn_lock_version $yarn_js")
}

# yarn_settings writes the .yarnrc.yml of a project of bark's in dir: its
# own cache, no scripts, the public registry.
yarn_settings() {
  printf '%s\n' 'cacheFolder: ./cache' 'enableGlobalCache: false' 'enableScripts: false' 'enableTelemetry: false' \
    'enableImmutableInstalls: false' 'checksumBehavior: throw' 'nodeLinker: pnp' 'npmRegistryServer: "https://registry.npmjs.org"' >"$1/.yarnrc.yml"
}

# yarn_metadata prints the __metadata block for a lockfile of yarn's: the
# lockfile version lock_version (yarn's own: an older one would have yarn
# migrate the lockfile, resolving the packages' dependencies again), and
# the cacheKey of the project's yarn.lock, which its checksums are of.
# Nothing when the yarn.lock has none.
yarn_metadata() {
  local lock_version=$1 lockfile=$2 key=""
  if [ -f "$lockfile" ] && [ ! -L "$lockfile" ]; then
    # The cacheKey, from the layout yarn writes (LF or CRLF line endings):
    # header comments, then __metadata with its version and cacheKey alone,
    # unquoted, then blank lines and the next top-level entry, or the end.
    # Any other layout (hand-edited YAML: quotes, comments, other keys or
    # indentation) has none: what's there isn't read as YAML.
    key=$(awk '
      { sub(/\r$/, "") }
      !m && (/^#/ || /^$/) { next }
      !m { if ($0 != "__metadata:") exit; m = 1; next }
      /^$/ { blank = 1; next }
      blank { if (/^[[:space:]]/) bad = 1; exit }
      /^  version: [0-9]+$/ && !version { version = 1; next }
      /^  cacheKey: [0-9a-z]+$/ && key == "" { key = substr($0, 13); next }
      { bad = 1; exit }
      END { if (m && !bad && version) print key }' "$lockfile" 2>/dev/null)
    [[ $key =~ ^[0-9a-z]+$ ]] || key=""
  fi
  if [ -n "$key" ]; then
    printf '__metadata:\n  version: %s\n  cacheKey: %s\n' "$lock_version" "$key"
  fi
}

# yarn_fetch has yarn fetch the packages given ("name@version checksum")
# into the cache of a project of its own, in the directory dir: its
# lockfile holds them alone, with their checksums and no dependencies, so
# yarn fetches nothing else and fails on a zip that doesn't match.
yarn_fetch() {
  local yarn=$1 dir=$2 metadata=$3 entry spec sep=""
  shift 3
  mkdir -p "$dir"
  {
    printf '{"name": "bark-library-code", "private": true, "dependencies": {'
    for entry in "$@"; do
      spec=${entry%% *}
      printf '%s"%s": "%s"' "$sep" "${spec%@*}" "${spec##*@}"
      sep=", "
    done
    printf '}}\n'
  } >"$dir/package.json"
  {
    printf '%s\n' "$metadata"
    for entry in "$@"; do
      spec=${entry%% *}
      printf '\n"%s@npm:%s":\n  version: %s\n  resolution: "%s@npm:%s"\n  checksum: %s\n  languageName: node\n  linkType: hard\n' \
        "${spec%@*}" "${spec##*@}" "${spec##*@}" "${spec%@*}" "${spec##*@}" "${entry#* }"
    done
  } >"$dir/yarn.lock"
  yarn_settings "$dir"
  clean_in "$dir" node "$yarn" install --mode=skip-build >/dev/null 2>&1
}

# yarn_install installs the packages given ("dest name@version checksum…")
# into each dest's node_modules, each from a zip of yarn's whose sha512 is
# one of its checksums (yarn:<checksum>, any cache key prefix left out).
# A dest is the directory of the yarn.lock that locks the package: each
# project's are fetched by its own yarn release, with its own cacheKey.
yarn_install() {
  if ! command -v unzip >/dev/null 2>&1; then
    echo "bark: library code: no unzip command, so packages locked by yarn aren't fetched" >&2
    return 0
  fi
  local entry dest dests=() d group
  for entry in "$@"; do
    read -r dest _ <<<"$entry"
    if [ ${#dests[@]} -eq 0 ] || ! printf '%s\n' "${dests[@]}" | grep -qxF -- "$dest"; then
      dests+=("$dest")
    fi
  done
  for d in "${dests[@]}"; do
    group=()
    for entry in "$@"; do
      read -r dest _ <<<"$entry"
      [ "$dest" = "$d" ] && group+=("$entry")
    done
    yarn_install_in "$d" "${group[@]}"
  done
}

# yarn_install_in installs, as yarn_install does, the packages given, all
# with the dest dest.
yarn_install_in() {
  local dest=$1 base where yarn="" metadata=""
  shift
  base=$(dest_base "$dest") || return 0

  # "name@version checksum": the first checksum, as yarn.lock has it.
  local wanted=() entry dir i=0 spec c
  for entry in "$@"; do
    read -r dest spec c _ <<<"$entry"
    if placeable "${spec%@*}" "$dest"; then
      local item="$spec ${c#yarn:}"
      if [ ${#wanted[@]} -eq 0 ] || ! printf '%s\n' "${wanted[@]}" | grep -qxF -- "$item"; then
        wanted+=("$item")
      fi
    fi
  done
  if [ ${#wanted[@]} -eq 0 ]; then
    return 0
  fi

  yarn_release "$(yarn_version "$base")"
  if [ "$yarn_js" != none ]; then
    yarn=$yarn_js
    metadata=$(yarn_metadata "$yarn_lock_version" "$base/yarn.lock")
  fi
  if [ -z "$yarn" ] || [ -z "$metadata" ]; then
    where="the repository root"
    [ "$dest" = . ] || where=$dest
    echo "bark: library code: in $where, no yarn release in packageManager (its package.json's, or the nearest one above) or no cacheKey in its yarn.lock, so packages locked by yarn there aren't fetched" >&2
    return 0
  fi

  dir=$(mktemp -d "$workdir/berry.XXXXXX")
  # One that can't be fetched, or doesn't match (or two versions of one
  # name), fails them all: then one by one.
  if [ "$(printf '%s\n' "${wanted[@]}" | cut -d' ' -f1 | sed 's/@[^@]*$//' | sort -u | wc -l | tr -d ' ')" -ne "${#wanted[@]}" ] ||
    ! yarn_fetch "$yarn" "$dir/all" "$metadata" "${wanted[@]}"; then
    for entry in "${wanted[@]}"; do
      i=$((i + 1))
      yarn_fetch "$yarn" "$dir/$i" "$metadata" "$entry"
    done
  fi

  local sums=""
  while IFS= read -r zip; do
    sums+="$(digest hex "$zip")"$'\n'
  done < <(find "$dir" -path '*/cache/*.zip' -type f)

  for entry in "$@"; do
    local name hashes zip="" c x
    read -r dest spec hashes <<<"$entry"
    name=${spec%@*}
    placeable "$name" "$dest" || continue
    for c in $hashes; do
      c=${c#yarn:}
      c=${c#*/}
      zip=$(awk -v h="$c" '$1 == h { sub(/^[^ ]* /, ""); print; exit }' <<<"$sums")
      [ -n "$zip" ] && break
    done
    if [ -z "$zip" ]; then
      echo "bark: library code: $spec: no zip matching the lockfile's checksum; left out" >&2
      continue
    fi
    unpacks_within "$spec" unzip -p "$zip" "node_modules/$name/*" || continue
    x=$(mktemp -d "$workdir/zip.XXXXXX")
    if unzip -q "$zip" "node_modules/$name/*" -d "$x" >/dev/null 2>&1 && [ -d "$x/node_modules/$name" ]; then
      place "$name" "$x/node_modules/$name" "$dest"
    else
      echo "bark: library code: $spec: couldn't unpack it; left out" >&2
    fi
  done
}

# wheel_unpacked prints how many bytes the wheel unpacks to, reading no
# further than ten times library-code-max-size.
wheel_unpacked() {
  clean python3 -I -c '
import sys, zipfile
limit, total = int(sys.argv[2]), 0  # after "unpacked"
with zipfile.ZipFile(sys.argv[3]) as z:
    for info in z.infolist():
        with z.open(info) as f:
            while total <= limit and (chunk := f.read(1 << 20)):
                total += len(chunk)
print(total)' unpacked "$unpack_bytes" "$1" 2>/dev/null
}

# pip_each runs pip with the arguments given on each requirement line
# after "--": all at once, then, as one failing fails them all, one by
# one. It prints the lines that went through.
pip_each() {
  local args=() r reqs
  while [ "$1" != -- ]; do
    args+=("$1")
    shift
  done
  shift
  reqs=$(mktemp "$workdir/requirements.XXXXXX")
  printf '%s\n' "$@" >"$reqs"
  if clean "$workdir/pip/bin/python" -I -m pip "${args[@]}" -r "$reqs" >/dev/null 2>&1; then
    printf '%s\n' "$@"
    return 0
  fi
  for r in "$@"; do
    printf '%s\n' "$r" >"$reqs"
    clean "$workdir/pip/bin/python" -I -m pip "${args[@]}" -r "$reqs" >/dev/null 2>&1 && printf '%s\n' "$r"
  done
}

# pip_group installs the requirement lines given, with the pip flags in
# pip_extra: it downloads their wheels, leaves out one over the cap or that
# unpacks to too much, and installs the rest from those files.
pip_extra=()
pip_group() {
  local flags=(--isolated --no-deps --only-binary=:all: --disable-pip-version-check --no-input --quiet)
  flags+=(${pip_extra[@]+"${pip_extra[@]}"})
  local wheels got=() r failed=()
  wheels=$(mktemp -d "$workdir/wheels.XXXXXX")
  while IFS= read -r r; do
    [ -n "$r" ] && got+=("$r")
  done < <(pip_each download "${flags[@]}" --index-url https://pypi.org/simple --dest "$wheels" -- "$@")
  for r in "$@"; do
    printf '%s\n' ${got[@]+"${got[@]}"} | grep -qxF -- "$r" || failed+=("${r%% *}")
  done
  if [ ${#failed[@]} -gt 0 ]; then
    echo "bark: library code: no wheel matching the lockfile for ${failed[*]}; the review goes on without them" >&2
  fi
  [ ${#got[@]} -eq 0 ] && return 0

  # The cap again, by the file: a wheel whose size pypi_size couldn't tell
  # got past it before the download.
  local w n
  for w in "$wheels"/*.whl; do
    [ -f "$w" ] && [ "$max_bytes" -gt 0 ] || continue
    if ! within_cap "$(basename "$w")" "$(wc -c <"$w" | tr -d ' ')"; then
      rm -f "$w"
      continue
    fi
    n=$(wheel_unpacked "$w")
    if ! [[ $n =~ ^[0-9]+$ ]] || [ "$n" -gt "$unpack_bytes" ]; then
      echo "bark: library code: $(basename "$w") left out: it unpacks to over ten times library-code-max-size ($max_mb MB), or couldn't be read" >&2
      rm -f "$w"
    fi
  done
  pip_each install "${flags[@]}" --no-index --find-links "$wheels" --no-compile --no-warn-script-location --prefix "$venv" -- "${got[@]}" >/dev/null
}

# pypi_install installs into .venv the wheels of the requirement lines
# given ("name==version", with --hash=sha256:… options to require).
pypi_install() {
  if [ "$venv_taken" = true ]; then
    echo "bark: library code: a .venv is already there, so no Python packages are installed" >&2
    return 0
  fi
  # pip in an environment of its own, made first: the size check runs on
  # it, and a failure leaves nothing in the checkout.
  if [ "$made_pip" = false ]; then
    if ! command -v python3 >/dev/null 2>&1 || ! clean python3 -I -m venv "$workdir/pip" >/dev/null 2>&1; then
      echo "bark: library code: couldn't make a Python environment (python3 -m venv), so no Python packages are installed" >&2
      venv_taken=true
      return 0
    fi
    made_pip=true
  fi

  # The cap, by the size of the wheel pip would pick.
  local sized=() r spec h wheel_hashes
  for r in "$@"; do
    spec=${r%% *}
    if [ "$max_bytes" -gt 0 ]; then
      wheel_hashes=()
      # shellcheck disable=SC2086 # the requirement's words
      for h in $r; do
        [[ $h == --hash=* ]] && wheel_hashes+=("${h#--hash=}")
      done
      within_cap "$spec" "$(pypi_size "${spec%%==*}" "${spec##*==}" ${wheel_hashes[@]+"${wheel_hashes[@]}"})" || continue
    fi
    sized+=("$r")
  done
  [ ${#sized[@]} -eq 0 ] && return 0

  # .venv without pip, never started: made once something is to go in it.
  if [ "$made_venv" = false ]; then
    if ! clean python3 -I -m venv --without-pip "$venv" >/dev/null 2>&1; then
      echo "bark: library code: couldn't make a Python environment (python3 -m venv), so no Python packages are installed" >&2
      venv_taken=true
      return 0
    fi
    made_venv=true
  fi
  echo "bark: library code: installing ${#sized[@]} Python package(s): ${sized[*]%% *}" >&2

  # pip checks every line's hashes once one has some: lines with hashes
  # and lines without go in separate runs.
  local hashed=() bare=()
  for r in "${sized[@]}"; do
    if [[ $r == *--hash=* ]]; then hashed+=("$r"); else bare+=("$r"); fi
  done
  if [ ${#hashed[@]} -gt 0 ]; then
    pip_extra=(--require-hashes)
    pip_group "${hashed[@]}"
  fi
  if [ ${#bare[@]} -gt 0 ]; then
    pip_extra=()
    pip_group "${bare[@]}"
  fi
  return 0
}

# sha256_file prints the lowercase hex sha256 digest of file.
sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    clean sha256sum "$1" 2>/dev/null | cut -d' ' -f1
  elif command -v shasum >/dev/null 2>&1; then
    clean shasum -a 256 "$1" 2>/dev/null | cut -d' ' -f1
  fi
}

# crate_size prints the Content-Length of url from a HEAD request; nothing
# when it can't tell or curl doesn't answer within 30 seconds.
crate_size() {
  local out
  out=$(clean curl -q -fsSIL --proto '=https' --proto-redir '=https' --max-time 30 "$1" 2>/dev/null) || return 0
  awk '{ sub(/\r$/, "") } /^HTTP\// { n = "" } tolower($1) == "content-length:" { n = $2 } END { if (n ~ /^[0-9]+$/) print n }' <<<"$out"
}

# tar_paths_safe reports whether every member name in the gzipped tarball
# is relative with no ".." segment.
tar_paths_safe() {
  local list
  list=$(tar -tzf "$1" 2>/dev/null) || return 1
  [ -n "$list" ] || return 1
  ! awk '/^\/|(^|\/)\.\.(\/|$)/ { found = 1; exit } END { exit !found }' <<<"$list"
}

# crate_target_ok reports whether $name-$version can be placed under
# $cargo_home/registry/src/index.crates.io-bark with no symlinks along
# the Bark-managed path segments and nothing already at the target.
crate_target_ok() {
  local name=$1 version=$2 base="$cargo_home" seg
  [ -n "$cargo_home" ] && [[ $cargo_home == /* ]] || return 1
  for seg in registry src index.crates.io-bark; do
    base="$base/$seg"
    [ -L "$base" ] && return 1
    if [ -e "$base" ] && [ ! -d "$base" ]; then
      return 1
    fi
  done
  [ ! -e "$base/$name-$version" ] && [ ! -L "$base/$name-$version" ]
}

# crate_install fetches name@version from static.crates.io with curl,
# verifies its size cap, sha256 checksum and archive paths, removes links,
# and places it in $cargo_home/registry/src/index.crates.io-bark/ with
# .cargo-ok. Always removes its own staging dir on return.
crate_install() {
  local dir
  dir=$(mktemp -d "$workdir/crate.XXXXXX") || {
    echo "bark: library code: $1@$2: no work directory; left out" >&2
    return 0
  }
  _crate_install "$dir" "$@"
  chmod -R u+rwX "$dir" 2>/dev/null
  rm -rf "$dir" "$dir.err"
}

_crate_install() {
  local dir=$1 name=$2 version=$3 hash=$4 spec="$2@$3"
  local url="https://static.crates.io/crates/$name/$name-$version.crate"
  local want=${hash#sha256:}
  case "$name$version" in
  *..*) return 0 ;;
  esac
  if ! crate_target_ok "$name" "$version"; then
    return 0
  fi
  if [ "$max_bytes" -gt 0 ]; then
    within_cap "$spec" "$(crate_size "$url")" || return 0
  fi

  local crate="$dir/$name-$version.crate"
  local curl_flags=(-q -fsSL --proto '=https' --proto-redir '=https' --max-time 60)
  local rc=0
  if [ "$max_bytes" -gt 0 ]; then
    curl_flags+=(--max-filesize "$max_bytes")
    clean curl "${curl_flags[@]}" "$url" 2>"$dir.err" | head -c $((max_bytes + 1)) >"$crate" || rc=$?
  else
    clean curl "${curl_flags[@]}" -o "$crate" "$url" >/dev/null 2>"$dir.err" || rc=$?
  fi
  if [ "$rc" -ne 0 ]; then
    if [ "$max_bytes" -gt 0 ] && [ "$rc" -eq 63 ]; then
      echo "bark: library code: $spec left out: over library-code-max-size ($max_mb MB)" >&2
    elif [ "$max_bytes" -gt 0 ] && { [ "$rc" -eq 23 ] || [ "$rc" -eq 141 ]; } && [ -f "$crate" ] &&
      ! within_cap "$spec" "$(wc -c <"$crate" | tr -d ' ')"; then
      return 0
    else
      echo "bark: library code: couldn't fetch $spec; the review goes on without it" >&2
    fi
    return 0
  fi
  within_cap "$spec" "$(wc -c <"$crate" | tr -d ' ')" || return 0

  local got
  got=$(sha256_file "$crate")
  if [ -z "$got" ] || [ "$got" != "$want" ]; then
    echo "bark: library code: $spec doesn't match Cargo.lock's checksum; left out" >&2
    return 0
  fi

  unpacks_within "$spec" gzip -dc "$crate" || return 0
  if ! tar_paths_safe "$crate"; then
    echo "bark: library code: $spec: unsafe path in archive; left out" >&2
    return 0
  fi
  mkdir "$dir/x"
  if ! tar -xzf "$crate" -C "$dir/x" --no-same-owner --no-same-permissions 2>/dev/null; then
    echo "bark: library code: $spec: couldn't unpack it; left out" >&2
    return 0
  fi
  unpacked_within "$spec" "$dir/x" || return 0

  local top="$dir/x/$name-$version"
  if [ ! -d "$top" ] || [ -L "$top" ] || [ "$(find "$dir/x" -mindepth 1 -maxdepth 1 | wc -l | tr -d ' ')" -ne 1 ]; then
    echo "bark: library code: $spec: not a single $name-$version directory in it; left out" >&2
    return 0
  fi
  if ! drop_links "$top"; then
    echo "bark: library code: $spec: couldn't remove its links; left out" >&2
    return 0
  fi
  local bad=""
  bad=$(find "$top" ! -type f ! -type d -print -quit 2>/dev/null) || bad=error
  if [ -n "$bad" ]; then
    echo "bark: library code: $spec: special file in archive; left out" >&2
    return 0
  fi

  crate_target_ok "$name" "$version" || return 0
  local crate_reg="$cargo_home/registry/src/index.crates.io-bark"
  local target="$crate_reg/$name-$version"
  local stage=""
  if ! { mkdir -p "$crate_reg" && stage=$(mktemp -d "$crate_reg/.bark-stage.XXXXXX") && mv "$top" "$stage/pkg" && printf '{"v":1}\n' >"$stage/pkg/.cargo-ok" && crate_target_ok "$name" "$version" && mv "$stage/pkg" "$target"; }; then
    echo "bark: library code: $spec: couldn't install it; left out" >&2
  fi
  if [ -n "$stage" ]; then
    chmod -R u+rwX "$stage" 2>/dev/null
    rm -rf "$stage"
  fi
  return 0
}

npm_name='(@[A-Za-z0-9][A-Za-z0-9._~-]*/)?[A-Za-z0-9][A-Za-z0-9._~-]*@[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?'
npm_dir='dir=[A-Za-z0-9._~@][A-Za-z0-9._~@-]*(/[A-Za-z0-9._~@][A-Za-z0-9._~@-]*)*'
npm_hash='(sha512-[A-Za-z0-9+/]{86}==|yarn:([0-9]+c[0-9]+/)?[0-9a-f]{128})'
pypi_name='[a-z0-9]([a-z0-9-]*[a-z0-9])?==[0-9]+(\.[0-9]+)*((a|b|rc)[0-9]+)?(\.post[0-9]+)?(\.dev[0-9]+)?'
crate_name='[A-Za-z0-9][A-Za-z0-9_-]*@[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?'

seen=""
skipped=0
for _ in 1 2 3; do
  # Bark's notes go to stderr, the packages to stdout, with Go modules,
  # which download-library-modules.sh fetches. Bark checks names, versions
  # and hashes; the filter is a second line.
  list=$(bark review --pr "$PR_NUMBER" --full --library-modules "--with-context=${BARK_WITH_CONTEXT:-true}" |
    grep -E "^(npm $npm_name( $npm_dir)?( $npm_hash)*|pypi $pypi_name( sha256:[0-9a-f]{64})*|crate $crate_name sha256:[0-9a-f]{64})\$" |
    sort -u || true)

  npms=()
  yarns=()
  pypis=()
  crates=()
  while IFS= read -r line; do
    [ -z "$line" ] && continue
    grep -qxF -- "$line" <<<"$seen" && continue
    seen=$(printf '%s\n%s' "$seen" "$line")
    read -r kind spec rest <<<"$line"
    dest=.
    hashes=$rest
    if [ "$kind" = npm ] && [[ $rest == dir=* ]]; then
      dest=${rest%% *}
      dest=${dest#dir=}
      if [[ $rest == *" "* ]]; then
        hashes=${rest#* }
      else
        hashes=""
      fi
    fi
    if [ -z "$hashes" ] && [ "$unhashed" != true ]; then
      skipped=$((skipped + 1))
      continue
    fi
    case $kind in
    npm)
      if [ "$max_bytes" -gt 0 ] && ! within_cap "$spec" "$(npm_size "${spec%@*}" "${spec##*@}")"; then
        continue
      fi
      if [ -z "$hashes" ]; then
        npms+=("$dest $spec")
      elif [[ $hashes == *sha512-* ]]; then
        # Only the integrities: npm pack's tarball has no yarn checksum.
        npms+=("$dest $spec $(tr ' ' '\n' <<<"$hashes" | grep '^sha512-' | tr '\n' ' ')")
      else
        yarns+=("$dest $spec $hashes")
      fi
      ;;
    pypi)
      # A requirement line pip checks the hashes of; its size is checked
      # once pip's environment is made.
      r=$spec
      for h in $hashes; do
        r+=" --hash=$h"
      done
      pypis+=("$r")
      ;;
    crate)
      crates+=("$spec $hashes")
      ;;
    esac
  done <<<"$list"
  if [ ${#npms[@]} -eq 0 ] && [ ${#yarns[@]} -eq 0 ] && [ ${#pypis[@]} -eq 0 ] && [ ${#crates[@]} -eq 0 ]; then
    break
  fi

  if [ ${#npms[@]} -gt 0 ] || [ ${#yarns[@]} -gt 0 ]; then
    if command -v npm >/dev/null 2>&1 && command -v node >/dev/null 2>&1; then
      all=(${npms[@]+"${npms[@]}"} ${yarns[@]+"${yarns[@]}"})
      specs=()
      for entry in "${all[@]}"; do
        read -r _ spec _ <<<"$entry"
        specs+=("$spec")
      done
      echo "bark: library code: fetching ${#all[@]} npm package(s): ${specs[*]}" >&2
      for entry in ${npms[@]+"${npms[@]}"}; do
        read -r dest spec hashes <<<"$entry"
        # shellcheck disable=SC2086 # the hashes, one word each
        npm_install "$dest" "${spec%@*}" "${spec##*@}" $hashes
      done
      if [ ${#yarns[@]} -gt 0 ]; then
        yarn_install "${yarns[@]}"
      fi
    else
      echo "bark: library code: no npm or node command on the runner, so no npm packages are fetched (add actions/setup-node before this action)" >&2
    fi
  fi
  if [ ${#pypis[@]} -gt 0 ]; then
    pypi_install "${pypis[@]}"
  fi
  if [ ${#crates[@]} -gt 0 ]; then
    if command -v curl >/dev/null 2>&1; then
      specs=()
      for entry in "${crates[@]}"; do
        read -r spec _ <<<"$entry"
        specs+=("$spec")
      done
      echo "bark: library code: fetching ${#crates[@]} crate(s): ${specs[*]}" >&2
      for entry in "${crates[@]}"; do
        read -r spec hash <<<"$entry"
        crate_install "${spec%@*}" "${spec##*@}" "$hash"
      done
    else
      echo "bark: library code: no curl command on the runner, so no Rust crates are fetched" >&2
    fi
  fi
done

if [ "$skipped" -gt 0 ]; then
  echo "bark: library code: $skipped package(s) left out: the lockfile records no hash to check them against (set library-code-without-hashes if all your packages come from the public registries)" >&2
fi

exit 0
