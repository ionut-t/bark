package imports

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

// ExportsEntry returns what a package.json's exports (decoded by
// DecodeOrdered) maps the subpath sub ("." or "./x") to, with the text a
// pattern's * stands for, and false if there are no exports. A subpath
// exports leaves out, or maps to null, gives nil. Of the patterns, the
// longest before the * wins, then the longest, as in TypeScript.
func ExportsEntry(exports any, sub string) (any, string, bool) {
	if exports == nil {
		return nil, "", false
	}

	obj, ok := exports.(JSONObject)
	isPaths := false
	for _, m := range obj {
		isPaths = isPaths || strings.HasPrefix(m.Key, ".")
	}

	if !ok || !isPaths { // conditions or a path for "." alone
		if sub == "." {
			return exports, "", true
		}

		return nil, "", true
	}

	var best *JSONMember
	star := ""
	for i, m := range obj {
		if m.Key == sub && !strings.Contains(m.Key, "*") {
			return m.Value, "", true
		}

		pre, suf, ok := strings.Cut(m.Key, "*")
		if !ok || strings.Contains(suf, "*") || !strings.HasPrefix(sub, pre) || !strings.HasSuffix(sub, suf) || len(sub) < len(pre)+len(suf) {
			continue
		}

		if best == nil || len(pre) > strings.Index(best.Key, "*") || len(pre) == strings.Index(best.Key, "*") && len(m.Key) > len(best.Key) {
			best, star = &obj[i], sub[len(pre):len(sub)-len(suf)]
		}
	}

	if best == nil {
		return nil, "", true
	}

	return best.Value, star, true
}

// ConditionTargets returns the paths an exports value can resolve to, in
// the order TypeScript tries them: a path, each of a list, the matching
// conditions in the manifest's order. * becomes star.
func ConditionTargets(v any, star string, conds []string) []string {
	switch t := v.(type) {
	case string:
		return []string{strings.ReplaceAll(t, "*", star)}
	case []any:
		var out []string
		for _, x := range t {
			out = append(out, ConditionTargets(x, star, conds)...)
		}

		return out
	case JSONObject:
		var out []string
		for _, m := range t {
			if slices.Contains(conds, m.Key) {
				out = append(out, ConditionTargets(m.Value, star, conds)...)
			}
		}

		return out
	}

	return nil
}

// The conditions TypeScript resolves exports with, for an importer that
// is an ES module and for a CommonJS one.
var (
	ImportConditions  = []string{"types", "import", "node", "default"}
	RequireConditions = []string{"types", "require", "node", "default"}
)

// DecodeOrdered decodes JSON like json.Unmarshal into an any, but objects
// as JSONObject, in order: exports conditions apply in the order written.
// Empty input is nil.
func DecodeOrdered(src []byte) (any, error) {
	if len(bytes.TrimSpace(src)) == 0 {
		return nil, nil
	}

	dec := json.NewDecoder(bytes.NewReader(src))
	var value func() (any, error)
	value = func() (any, error) {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}

		switch tok {
		case json.Delim('{'):
			var obj JSONObject
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return nil, err
				}

				v, err := value()
				if err != nil {
					return nil, err
				}

				obj = append(obj, JSONMember{k.(string), v})
			}

			_, err := dec.Token()
			return obj, err
		case json.Delim('['):
			arr := []any{}
			for dec.More() {
				v, err := value()
				if err != nil {
					return nil, err
				}

				arr = append(arr, v)
			}

			_, err := dec.Token()
			return arr, err
		}

		return tok, nil
	}

	v, err := value()
	if err != nil {
		return nil, err
	}

	if _, err := dec.Token(); err == nil {
		return nil, errors.New("unexpected input after the JSON value")
	} else if !errors.Is(err, io.EOF) {
		return nil, err
	}

	return v, nil
}

// JSONObject is a JSON object with its members in order.
type JSONObject []JSONMember

type JSONMember struct {
	Key   string
	Value any
}
