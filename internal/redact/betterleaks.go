package redact

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"

	"github.com/betterleaks/betterleaks/v2/config"
	"github.com/betterleaks/betterleaks/v2/report"
	"github.com/betterleaks/betterleaks/v2/scan"
	"github.com/betterleaks/betterleaks/v2/sources"
	"github.com/betterleaks/betterleaks/v2/sources/prefilter"
)

// Betterleaks (https://github.com/betterleaks/betterleaks) adds its few
// hundred rules to Bark's own. Everything it uses is in this file, so a
// change to its API (v2 is still a release candidate) stays here.

// highConfidence is Betterleaks' confidence for a rule that matches a
// secret's format rather than a name and some entropy.
const highConfidence = "high"

// skipRules are Betterleaks rules whose matches aren't secrets.
var skipRules = map[string]bool{"generic-username": true}

// urlPasswordRule is the Betterleaks rule whose match is a URL's password.
const urlPasswordRule = "generic-credential-uri"

// quiet discards Betterleaks' logs; Bark warns about what it masks itself.
var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// leaks is Betterleaks set up to scan text: its rules, and its prefilter,
// which skips files by their path (lock files, vendored code).
type leaks struct {
	scanner *scan.Scanner
	skip    sources.PrefilterFunc
}

// loadLeaks loads Betterleaks' rules once: about 40 ms.
var loadLeaks = sync.OnceValues(func() (leaks, error) {
	cfg, err := config.Default(config.WithLogger(quiet))
	if err != nil {
		return leaks{}, err
	}
	// No decoding: a secret found in decoded text isn't in the text, so
	// it can't be masked.
	s, err := scan.New(cfg, scan.WithLogger(quiet), scan.WithMaxDecodeDepth(0))
	if err != nil {
		return leaks{}, err
	}
	skip, err := prefilter.Compile(cfg.PrefilterExpr, prefilter.Options{Logger: quiet})
	if err != nil {
		return leaks{}, err
	}
	return leaks{scanner: s, skip: skip}, nil
})

// fileSource yields text in runs of lines that are part of the same file,
// with its path, leaving out the files skip says to. Lines that may not be
// part of a file have no path, so none of them are left out.
type fileSource struct {
	lines []string
	at    []position
	skip  sources.PrefilterFunc
}

func (src fileSource) Fragments(ctx context.Context, yield sources.FragmentsFunc) error {
	for start := 0; start < len(src.lines); {
		path := src.at[start].path()
		end := start + 1
		for end < len(src.lines) && src.at[end].path() == path {
			end++
		}

		f := sources.Fragment{Raw: strings.Join(src.lines[start:end], "\n"), StartLine: start + 1}
		if path != "" {
			f.SetAttr(sources.AttrPath, path)
		}
		if src.skip == nil || !src.skip(f.Attributes) {
			if err := yield(f, nil); err != nil {
				return err
			}
		}
		start = end
	}

	return nil
}

// maskBetterleaks masks what Betterleaks finds in lines, in place, adding a
// Match for each secret to matches. at is the lines' positions. Lines keep
// their count. If Betterleaks can't load or scan, the lines are left to
// Bark's own rules.
func maskBetterleaks(lines []string, at []position, matches *[]Match) {
	l, err := loadLeaks()
	if err != nil {
		return
	}
	var found []report.Finding
	// Scan only fails through the handler, the source or ctx, none of
	// which fail here.
	_, _ = l.scanner.Scan(context.Background(), fileSource{lines: lines, at: at, skip: l.skip}, func(f report.Finding) error {
		found = append(found, f)
		return nil
	})
	for _, f := range found {
		maskFinding(lines, at, f, matches)
	}
}

// maskFinding replaces f's secret with a placeholder on the lines f spans. A
// secret over several lines is masked a line at a time.
func maskFinding(lines []string, at []position, f report.Finding, matches *[]Match) {
	secret := f.Match.Value
	generic := f.Confidence != highConfidence
	switch {
	// A rule that matches a file by its path finds no text.
	case strings.TrimSpace(secret) == "", skipRules[f.RuleID]:
		return
	// Bark's own rules masked it first, and the placeholder is in a URL
	// or after a name that Betterleaks takes for a secret. In a URL's
	// password, what's around the placeholder is secret too.
	case Masked(secret) && f.RuleID != urlPasswordRule:
		return
	// The docs' "password", or one filled in at runtime.
	case generic && isPlaceholderPassword(secret):
		return
	}
	// Mask it on the lines Betterleaks says it spans or, if it isn't
	// there, wherever it is: a secret is never sent because its line
	// numbers were off.
	first, last := f.Location.StartLine-1, f.Location.EndLine-1
	line, masked := maskSecret(lines, secret, f.RuleID, max(first, 0), min(max(last, first), len(lines)-1))
	if !masked {
		line, masked = maskSecret(lines, secret, f.RuleID, 0, len(lines)-1)
	}
	if masked {
		*matches = append(*matches, Match{
			Kind:    f.RuleID,
			File:    at[line].file,
			ID:      id(secret),
			Line:    line,
			Generic: generic,
		})
	}
}

// maskSecret masks each line of secret in lines[first:last+1] and returns
// the first line it masked, and whether it masked any.
func maskSecret(lines []string, secret, kind string, first, last int) (int, bool) {
	at, masked := 0, false
	for part := range strings.SplitSeq(secret, "\n") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		for i := first; i <= last; i++ {
			if !strings.Contains(lines[i], part) {
				continue
			}
			lines[i] = strings.ReplaceAll(lines[i], part, placeholder(kind))
			if !masked || i < at {
				at = i
			}
			masked = true
		}
	}
	return at, masked
}
