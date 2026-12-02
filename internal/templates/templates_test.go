package templates

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

func TestActionRef(t *testing.T) {
	t.Parallel()

	tests := []struct {
		version string
		want    string
	}{
		{"v2.35.0", "v2.35.0"},
		{"v3.0.1", "v3.0.1"},
		// Anything that isn't a release tag follows the major version.
		{"dev", "v2"},
		{"dev-abc1234", "v2"},
		{"", "v2"},
		{"v2.35.0-0.20261121120000-abcdef123456", "v2"},
		{"v2.35.0+dirty", "v2"},
		{"2.35.0", "v2"},
	}
	for _, tt := range tests {
		t.Run(tt.version, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, actionRef(tt.version))
		})
	}
}

func TestActionTemplatesArePinned(t *testing.T) {
	t.Parallel()

	uses := regexp.MustCompile(`uses: ionut-t/bark/\.github/actions/[a-z-]+@(\S+)`)
	templates := map[string]string{
		"review":         renderAction(defaultReviewActionTemplate, "v2.35.0"),
		"pr-description": renderAction(defaultPRDescriptionActionTemplate, "v2.35.0"),
		"combined":       renderAction(defaultCombinedActionTemplate, "v2.35.0"),
	}
	for name, tmpl := range templates {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			refs := uses.FindAllStringSubmatch(tmpl, -1)
			if assert.NotEmpty(t, refs, "no bark action in the template") {
				for _, m := range refs {
					assert.Equal(t, "v2.35.0", m[1])
				}
			}
			assert.NotContains(t, tmpl, "{{ACTION_REF}}")
			// The action installs the release it comes from; a
			// bark-version here would let the two drift apart.
			assert.NotContains(t, tmpl, "bark-version")
		})
	}
}

func TestDefaultActionTemplatesUseThisVersion(t *testing.T) {
	t.Parallel()

	// Tests build without release ldflags, so the version isn't a tag.
	assert.Contains(t, GetDefaultReviewActionTemplate(), "bark-review@v2\n")
	assert.Contains(t, GetDefaultPRDescriptionActionTemplate(), "bark-pr-description@v2\n")
	assert.Contains(t, GetDefaultCombinedActionTemplate(), "bark-review@v2\n")
}

func TestDefaultInstructionsAreEmbedded(t *testing.T) {
	assert.NotEmpty(t, GetDefaultCommitInstructions())
	assert.Equal(t, defaultCommitInstructions, GetDefaultCommitInstructions())
	assert.NotEmpty(t, GetDefaultPRInstructions())
	assert.Equal(t, defaultPRInstructions, GetDefaultPRInstructions())
}

// The review action resolves the threads of fixed findings by default
// (inline-comments on, resolve-fixed on), and GitHub refuses that to a
// token without contents: write. Jobs that only describe the PR keep
// contents: read.
func TestActionTemplatePermissions(t *testing.T) {
	t.Parallel()

	type workflow struct {
		Jobs map[string]struct {
			Permissions map[string]string `yaml:"permissions"`
			Steps       []struct {
				Uses string `yaml:"uses"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}

	// Each job's bark action and the contents permission it needs.
	type job struct{ action, contents string }
	review := job{"bark-review", "write"}
	describe := job{"bark-pr-description", "read"}

	tests := []struct {
		name string
		tmpl string
		jobs map[string]job
	}{
		{"review", GetDefaultReviewActionTemplate(), map[string]job{"review": review}},
		{"pr-description", GetDefaultPRDescriptionActionTemplate(), map[string]job{"pr-description": describe}},
		{"combined", GetDefaultCombinedActionTemplate(), map[string]job{"pr-description": describe, "review": review}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var wf workflow
			require.NoError(t, yaml.Unmarshal([]byte(tt.tmpl), &wf))
			assert.ElementsMatch(t, slices.Collect(maps.Keys(tt.jobs)), slices.Collect(maps.Keys(wf.Jobs)))
			for name, want := range tt.jobs {
				got, ok := wf.Jobs[name]
				if !assert.True(t, ok, "job %s missing", name) {
					continue
				}
				var actions []string
				for _, step := range got.Steps {
					if strings.Contains(step.Uses, "ionut-t/bark/") {
						actions = append(actions, step.Uses)
					}
				}
				if assert.Len(t, actions, 1, "job %s: bark actions", name) {
					assert.Contains(t, actions[0], "/"+want.action+"@", "job %s", name)
				}
				assert.Equal(t, want.contents, got.Permissions["contents"], "job %s: contents", name)
				assert.Equal(t, "write", got.Permissions["pull-requests"], "job %s: pull-requests", name)
			}
		})
	}
}
