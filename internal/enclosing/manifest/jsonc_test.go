package manifest

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStripJSONC(t *testing.T) {
	src := `{
  // a comment
  "a": "http://x/*not a comment*/", /* a block
  comment */ "b": [1, 2,],
  "c": "quote \" // still a string", // a comma before a comment
}`

	var got map[string]any
	require.NoError(t, json.Unmarshal(StripJSONC([]byte(src)), &got))

	assert.Equal(t, map[string]any{"a": "http://x/*not a comment*/", "b": []any{1.0, 2.0}, "c": "quote \" // still a string"}, got)
}
