package enclosing

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/diffs"
	"github.com/ionut-t/bark/v2/internal/enclosing/library"
	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/odvcencio/gotreesitter/grammars"
)

// with returns c showing its enclosing declarations, then related, then lib.
func (c Context) with(related, lib []piece.Piece) Context {
	c.Related, c.library = related, lib

	c.Text = formatDeclarations(c.decls)
	if len(related) > 0 {
		c.Text += "\n" + FormatRelated(related) + "\n"
	}
	if len(lib) > 0 {
		c.Text += "\n" + library.Format(lib) + "\n"
	}

	c.Code = nil
	for _, d := range c.decls {
		c.Code = append(c.Code, strings.Split(d.text, "\n")...)
	}
	for _, pc := range related {
		c.Code = append(c.Code, pc.Lines...)
	}

	return c
}

// formatDeclarations renders decls, ordered by file, as a prompt section;
// "" if there are none.
func formatDeclarations(decls []declaration) string {
	if len(decls) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("\n## Enclosing Code Context\n")
	sb.WriteString("_Read-only reference showing how the changed code is defined and used. This is NOT under review — only the diff below is. Use it to judge correctness in context (signatures, types, call sites, surrounding control flow) and to avoid false positives about seemingly undefined or unused symbols._\n")

	file, langClass := "", ""
	for i, d := range decls {
		if i == 0 || d.file != file {
			file, langClass = d.file, "text"
			if entry := grammars.DetectLanguage(file); entry != nil {
				langClass = entry.Name
			} else if ext := strings.TrimPrefix(filepath.Ext(file), "."); ext != "" {
				langClass = ext
			}
			fmt.Fprintf(&sb, "\n### File: %s\n", file)
		}
		fmt.Fprintf(&sb, "```%s\n%s\n```\n", langClass, d.text)
	}

	return sb.String()
}

// Fit returns c with a Text of at most size bytes. What doesn't fit is left
// out in whole pieces: library code first, then related code, then enclosing
// declarations, so nothing of one kind is kept once a more useful kind had
// to give something up. Within a kind, each piece that still fits is kept:
// declarations by their share of changed lines, tests last (as keepDensest
// ranks them), related and library code in the order they are shown.
func (c Context) Fit(size int) Context {
	if len(c.Text) <= max(size, 0) {
		return c
	}

	declsOnly := c.with(nil, nil)
	if len(declsOnly.Text) > size {
		kept := pack(len(c.decls), c.declsByUse(), func(keep []bool) bool {
			return len(formatDeclarations(pick(c.decls, keep, true))) <= size
		})

		out := declsOnly
		out.decls = pick(c.decls, kept, true)
		out = out.with(nil, nil)
		out.leftOut = c.leaveOut(pick(c.decls, kept, false), c.Related, c.library)
		return out
	}

	if len(c.with(c.Related, nil).Text) > size {
		kept := pack(len(c.Related), nil, func(keep []bool) bool {
			return len(c.with(pick(c.Related, keep, true), nil).Text) <= size
		})

		out := c.with(pick(c.Related, kept, true), nil)
		out.leftOut = c.leaveOut(nil, pick(c.Related, kept, false), c.library)
		return out
	}

	kept := pack(len(c.library), nil, func(keep []bool) bool {
		return len(c.with(c.Related, pick(c.library, keep, true)).Text) <= size
	})
	out := c.with(c.Related, pick(c.library, kept, true))
	out.leftOut = c.leaveOut(nil, nil, pick(c.library, kept, false))
	return out
}

// declsByUse returns the indices of c's declarations, the ones to keep
// first when they don't all fit.
func (c Context) declsByUse() []int {
	order := make([]int, len(c.decls))
	for i := range order {
		order[i] = i
	}

	slices.SortStableFunc(order, func(i, j int) int {
		a, b := c.decls[i], c.decls[j]
		if at, bt := diffs.IsTestPath(a.file), diffs.IsTestPath(b.file); at != bt {
			if bt {
				return -1
			}
			return 1
		}
		// a.changed/a.lines vs b.changed/b.lines, without division.
		if d := cmp.Compare(b.changed*a.lines, a.changed*b.lines); d != 0 {
			return d
		}
		return cmp.Compare(a.lines, b.lines)
	})

	return order
}

// pack marks which of n pieces to keep, tried in order (nil: as they are):
// each one that still fits with those kept before it.
func pack(n int, order []int, fits func(keep []bool) bool) []bool {
	keep := make([]bool, n)
	for i := range n {
		at := i
		if order != nil {
			at = order[i]
		}
		keep[at] = true
		keep[at] = fits(keep)
	}
	return keep
}

// pick returns the items whose mark in keep is want; nil if none.
func pick[T any](items []T, keep []bool, want bool) []T {
	var out []T
	for i, item := range items {
		if keep[i] == want {
			out = append(out, item)
		}
	}
	return out
}

// leftOut is what Fit took out of a Context, and how much of each kind
// there was.
type leftOut struct {
	decls                         []declaration
	related, library              []piece.Piece
	ofDecls, ofRelated, ofLibrary int
}

func (c Context) leaveOut(decls []declaration, related, lib []piece.Piece) leftOut {
	return leftOut{
		decls:     decls,
		related:   related,
		library:   lib,
		ofDecls:   len(c.decls),
		ofRelated: len(c.Related),
		ofLibrary: len(c.library),
	}
}

// LeftOutSummary counts what Fit left out, on one line and without names;
// "" if nothing.
func (c Context) LeftOutSummary() string {
	var parts []string
	add := func(n, of int, what string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d of %d %s", n, of, what))
		}
	}
	add(len(c.leftOut.decls), c.leftOut.ofDecls, "enclosing declarations")
	add(len(c.leftOut.related), c.leftOut.ofRelated, "pieces of related code")
	add(len(c.leftOut.library), c.leftOut.ofLibrary, "pieces of library code")

	if n := len(parts); n > 1 {
		return strings.Join(parts[:n-1], ", ") + " and " + parts[n-1]
	}
	return strings.Join(parts, "")
}

// list names what was left out, one line each after a heading; "" if
// nothing.
func (l leftOut) list() string {
	if len(l.decls)+len(l.related)+len(l.library) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("left out to fit the prompt limit:")
	for _, d := range l.decls {
		fmt.Fprintf(&sb, "\n  %s %s: %d lines, %d changed", d.file, d.name, d.lines, d.changed)
	}
	for _, pc := range l.related {
		fmt.Fprintf(&sb, "\n  %s:%d-%d (%s)", pc.Path, pc.Start, pc.End, pc.Label)
	}
	for _, pc := range l.library {
		fmt.Fprintf(&sb, "\n  %s (%s)", pc.Path, pc.Label)
	}
	return sb.String()
}
