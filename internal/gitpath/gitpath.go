// Package gitpath decodes paths as git prints them in a diff's headers.
package gitpath

import (
	"strconv"
	"strings"
)

// Unquote undoes git's C-style quoting, which it puts on a path with unusual
// characters. An unquoted path comes back as is. It returns "" and false if a
// quoted one can't be decoded.
//
// It reads git's default quoting (core.quotePath on), where bytes outside
// ASCII are octal escapes. With it off, a raw byte that isn't UTF-8 in a
// quoted path doesn't decode exactly.
func Unquote(p string) (string, bool) {
	if !strings.HasPrefix(p, `"`) {
		return p, true
	}

	u, err := strconv.Unquote(p)

	return u, err == nil
}

// FromHeader reads a path as git prints it after "--- ", "+++ ",
// "rename from ", "rename to " or "copy to ": quoted if it has unusual
// characters, and with prefix, which is removed. After "--- " and "+++ ", a
// path with a space is followed by a tab, which is dropped. It is "" for
// /dev/null, and for a quoted path that can't be decoded.
//
// It doesn't cover the timestamp a plain `diff -u` puts after the tab.
func FromHeader(p, prefix string) string {
	p = strings.TrimSuffix(p, "\t")
	if p == "/dev/null" {
		return ""
	}

	p, _ = Unquote(p)

	return strings.TrimPrefix(p, prefix)
}
