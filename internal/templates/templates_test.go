package templates

import (
	"regexp"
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

	templates := map[string]string{
		"review":         GetDefaultReviewActionTemplate(),
		"pr-description": GetDefaultPRDescriptionActionTemplate(),
		"combined":       GetDefaultCombinedActionTemplate(),
	}
	for name, tmpl := range templates {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var wf workflow
			require.NoError(t, yaml.Unmarshal([]byte(tmpl), &wf))
			require.NotEmpty(t, wf.Jobs)
			for jobName, job := range wf.Jobs {
				reviews := false
				for _, step := range job.Steps {
					if strings.Contains(step.Uses, "/bark-review@") {
						reviews = true
					}
				}
				want := "read"
				if reviews {
					want = "write"
				}
				assert.Equal(t, want, job.Permissions["contents"], "job %s: contents", jobName)
				assert.Equal(t, "write", job.Permissions["pull-requests"], "job %s: pull-requests", jobName)
			}
		})
	}
}
