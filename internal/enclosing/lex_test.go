package enclosing

import (
	"cmp"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDeletedAboveLines(t *testing.T) {
	// d is the line after the deleted block: true if the block is no part
	// of what is on d, false if it ends with d's decorators or attributes.
	tests := []struct {
		name    string
		file    string // a.ts if empty
		removed []string
		want    bool
	}{
		{"a function", "", []string{"func old() {", "}", ""}, true},
		{"a doc comment", "", []string{"// kept is one."}, true},
		{"a decorator", "", []string{"@staticmethod"}, false},
		{"a Rust attribute", "", []string{"#[inline]"}, false},
		{"a decorator then a blank line", "", []string{"@cache", ""}, false},
		{"a multi-line decorator", "", []string{"@pytest.mark.parametrize(", "    \"x\",", "    [1, 2],", ")"}, false},
		{"a multi-line Angular decorator", "", []string{"@Component({", "  selector: 'app-x',", "})"}, false},
		{"a multi-line Rust attribute", "", []string{"#[derive(", "    Debug,", ")]"}, false},
		{"a decorated function", "", []string{"@cache", "def old():", "    return 1", ""}, true},
		{"a decorated field", "", []string{"  @Input() name: string;"}, true},
		{"a decorator then its field", "", []string{"  @Input()", "  name: string;"}, true},
		{"a decorated method", "", []string{"  @HostListener('click')", "  onClick() {", "    return 1;", "  }"}, true},
		{"the end of a function before it", "", []string{"    return 1;", "  }", "@Component({", "})"}, false},
		{"a lone @", "", []string{"@"}, true},
		{"a decorator and a comment", "a.py", []string{"@cache  # memoized"}, false},
		{"a decorator with arguments and a comment", "", []string{"@Input() // the name"}, false},
		{"a bracket in a decorator's string", "", []string{`@deprecated("use foo() instead :)")`}, false},
		{"a bracket in a multi-line decorator's string", "a.py", []string{"@pytest.mark.parametrize(", `    "expr",`, `    [")"],`, ")"}, false},
		{"a bracket in a template string", "", []string{"@Component({", "  template: `<p>(</p>`,", "})"}, false},
		{"a bracket in a decorator's comment", "", []string{"@Component({", "  selector: 'app-x', // (was app-y", "})"}, false},
		{"a bracket in a decorator's Python comment", "a.py", []string{"@pytest.mark.parametrize(  # (cases", "    \"x\", [1],", ")"}, false},
		{"a bracket in a decorator's block comment", "", []string{"@Component({ /* ( */", "})"}, false},
		{"a decorated call with a bracket in a string", "", []string{`@foo("(") bar()`}, true},
		{"an escaped quote in a decorator's string", "", []string{`@deprecated("say \")\"")`}, false},
		{"a Rust attribute then a function with lifetimes", "a.rs", []string{"#[inline]", "fn f<'a>(x: &'a str) -> &'a str {", "    x", "}"}, true},
		{"a Rust function with bracket chars then an attribute", "a.rs", []string{"fn f(c: char) -> bool {", "    c == '(' || c == '\"'", "}", "#[inline]"}, false},
		{"a Rust function with escaped and multi-byte chars then an attribute", "a.rs", []string{"fn f(c: char) -> bool {", "    c == '\\'' || c == '\\u{28}' || c == 'é' || c == '('", "}", "#[inline]"}, false},
		{"a Rust attribute with a lifetime then a function", "a.rs", []string{"#[inline]", "fn f<'a>(x: &'a str) -> char {", "    '('", "}"}, true},
		{"a block comment before a decorator's arguments", "", []string{"@Component /* note */ ({", "  selector: 'app-x',", "})"}, false},
		{"a Rust line ending in a char's escape", "a.rs", []string{"let c = '\\"}, true},
		{"a string after a decorator's name", "a.scss", []string{`@import "foo.css";`}, true},
		{"a string between a decorator's name and arguments", "", []string{`@foo "bar" ()`}, true},
		{"a bracket in a Rust attribute's string", "a.rs", []string{"#[doc = \"(\"]"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := cmp.Or(tt.file, "a.ts")
			repo := fakeRepo{file: "x\nkept\n"}
			got := deletedAboveLines(deleteDiff(repo, file, 2, tt.removed...))
			assert.Equal(t, map[string]map[int]bool{file: {2: tt.want}}, got)
		})
	}

	t.Run("a deletion replaced by an added line", func(t *testing.T) {
		diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -2,2 +2,2 @@\n-old\n+new\n kept\n"
		assert.Empty(t, deletedAboveLines(diff)["a.go"])
	})

	const header = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n"

	// With no new lines, git gives the line before the deletion.
	t.Run("a deletion without context", func(t *testing.T) {
		assert.Equal(t, map[string]map[int]bool{"a.go": {3: true}}, deletedAboveLines(header+"@@ -3 +2,0 @@\n-old\n"))
		assert.Equal(t, map[string]map[int]bool{"a.go": {1: true}}, deletedAboveLines(header+"@@ -1 +0,0 @@\n-old\n"))
	})

	t.Run("a hunk header that doesn't parse", func(t *testing.T) {
		assert.Empty(t, deletedAboveLines(header+"@@ nonsense @@\n-old\n"))
		assert.Empty(t, deletedAboveLines(header+"@@ -1 +99999999999999999999 @@\n-old\n"))
	})

	const hunk = "@@ -5,2 +5 @@\n-old\n kept\n"
	want := map[string]map[int]bool{"a.go": {5: true}}

	t.Run("content that looks like a file header after a bad one", func(t *testing.T) {
		assert.Empty(t, deletedAboveLines(header+"@@ nonsense @@\n+++ b/fake.go\n"+hunk))
	})

	t.Run("a bad header without a space after a good hunk", func(t *testing.T) {
		assert.Equal(t, want, deletedAboveLines(header+hunk+"@@bad @@\n-old\n"))
	})

	t.Run("a combined section", func(t *testing.T) {
		combined := "diff --cc c.go\nindex 1,2..3\n--- a/c.go\n+++ b/c.go\n@@@ -2,2 -2,2 +2,1 @@@\n--old\n  kept\n"
		assert.Equal(t, want, deletedAboveLines(header+hunk+combined))
		assert.Equal(t, want, deletedAboveLines(combined+header+hunk))
	})
}

func TestRustChar(t *testing.T) {
	// How many bytes after the opening ' a char literal takes; 0 for a
	// lifetime or a quote that doesn't close on its line.
	tests := []struct {
		s    string
		want int
	}{
		{"'('", 2},
		{"'é'", 3},
		{`'\''`, 3},
		{`'\u{28}'`, 7},
		{"'a>", 0},
		{"'a", 0},
		{"'", 0},
		{`'\`, 0},
		{`'\'`, 0},
		{"'\\\nlet x = '('", 0},
		{"'\\u\nlet x = '('", 0},
		{"'\n'", 0},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, rustChar(tt.s), "%q", tt.s)
	}
}
