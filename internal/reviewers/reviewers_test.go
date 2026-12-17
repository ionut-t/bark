package reviewers

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigUnpacksEmbeddedReviewers(t *testing.T) {
	storage := t.TempDir()
	require.NoError(t, Config(storage, false))

	list, err := Get(storage)
	require.NoError(t, err)
	require.NotEmpty(t, list)

	names := make([]string, 0, len(list))
	for _, r := range list {
		names = append(names, r.Name)
		assert.NotEmpty(t, r.Prompt, "reviewer %q has an empty prompt", r.Name)
	}
	assert.Contains(t, names, "Linus Torvalds")
}

func TestConfigKeepsUserEditsUnlessReset(t *testing.T) {
	storage := t.TempDir()
	require.NoError(t, Config(storage, false))

	path, err := GetPath(storage, "Yoda")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("edited"), 0o644))

	require.NoError(t, Config(storage, false))
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "edited", string(content))

	require.NoError(t, Config(storage, true))
	content, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.NotEqual(t, "edited", string(content))
}

func TestGetMissingStorage(t *testing.T) {
	_, err := Get(filepath.Join(t.TempDir(), "missing"))
	assert.Error(t, err)
}

func TestFind(t *testing.T) {
	list := []Reviewer{
		{Name: "Linus Torvalds", Prompt: "linus"},
		{Name: "Rob Pike", Prompt: "rob"},
	}

	got, err := Find("pike", list)
	require.NoError(t, err)
	assert.Equal(t, "rob", got.Prompt)

	got, err = Find("LINUS", list)
	require.NoError(t, err)
	assert.Equal(t, "Linus Torvalds", got.Name)

	_, err = Find("yoda", list)
	assert.EqualError(t, err, "reviewer 'yoda' not found")

	_, err = Find("anyone", nil)
	assert.Error(t, err)
}

func TestFindByName(t *testing.T) {
	list := []Reviewer{
		{Name: "Dr. House", Prompt: "dr house"},
		{Name: "House", Prompt: "house"},
		{Name: "Rob Pike", Prompt: "pike"},
		{Name: "Robert Griesemer", Prompt: "griesemer"},
	}

	tests := []struct {
		name    string
		query   string
		want    string
		wantErr string
	}{
		{name: "exact name wins over a longer name containing it", query: "house", want: "House"},
		{name: "exact name ignores case", query: "HOUSE", want: "House"},
		{name: "unique part of a name", query: "pike", want: "Rob Pike"},
		{name: "unique part ignores case", query: "GRIESE", want: "Robert Griesemer"},
		{
			name:    "part of several names is ambiguous",
			query:   "rob",
			wantErr: "reviewer 'rob' matches several reviewers: Rob Pike, Robert Griesemer",
		},
		{name: "no match", query: "yoda", wantErr: "reviewer 'yoda' not found"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Find(tt.query, list)
			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Name)
		})
	}

	t.Run("names equal but for case are ambiguous", func(t *testing.T) {
		cased := []Reviewer{{Name: "House", Prompt: "one"}, {Name: "HOUSE", Prompt: "two"}}
		for _, query := range []string{"House", "HOUSE", "house"} {
			_, err := Find(query, cased)
			assert.EqualError(t, err, "reviewer '"+query+"' matches several reviewers: House, HOUSE")
		}
	})
}

func TestFromFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Grumpy Dev.md")
	require.NoError(t, os.WriteFile(path, []byte("Be grumpy."), 0o644))

	got, err := FromFile(path)
	require.NoError(t, err)
	assert.Equal(t, &Reviewer{Name: "Grumpy Dev", Prompt: "Be grumpy.", Path: path}, got)

	_, err = FromFile(filepath.Join(t.TempDir(), "missing.md"))
	assert.ErrorContains(t, err, "error reading reviewer file")
}

func TestFromRepo(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	root := t.TempDir()
	t.Chdir(root)
	require.NoError(t, exec.Command("git", "init", "-q").Run())
	sub := filepath.Join(root, "internal", "pkg")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	t.Chdir(sub)

	_, err := FromRepo(context.Background())
	require.ErrorIs(t, err, os.ErrNotExist, "no reviewer file")

	// Found at the repository's root, not the working directory.
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".bark"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, RepoFile), []byte("Repo persona."), 0o644))
	r, err := FromRepo(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "reviewer", r.Name)
	assert.Equal(t, "Repo persona.", r.Prompt)
	assert.NotEmpty(t, r.Path)

	require.NoError(t, os.Remove(filepath.Join(root, RepoFile)))
	require.NoError(t, os.Mkdir(filepath.Join(root, RepoFile), 0o755))
	_, err = FromRepo(context.Background())
	require.Error(t, err)
	assert.NotErrorIs(t, err, os.ErrNotExist, "a directory is reported, not taken as none")
	assert.ErrorContains(t, err, "is not a file")
}

// Outside a repository, the working directory is the root.
// The heading of a posted review names a built-in or saved reviewer. One
// read from a file isn't named: the repository's .bark/reviewer.md would
// be "reviewer".
func TestDisplayName(t *testing.T) {
	found, err := Find("pike", []Reviewer{{Name: "Rob Pike", Prompt: "rob"}})
	require.NoError(t, err)
	assert.Equal(t, "Rob Pike", found.DisplayName())

	embedded, err := GetEmbedded("Yoda")
	require.NoError(t, err)
	assert.Equal(t, "Yoda", embedded.DisplayName())

	// A saved reviewer's file name can hold a line break, which would end
	// the "bark: reviewer:" line the review action reads it from.
	multiline := Reviewer{Name: "Release\nAuditor\t ", Prompt: "p"}
	assert.Equal(t, "Release Auditor", multiline.DisplayName())

	path := filepath.Join(t.TempDir(), "reviewer.md")
	require.NoError(t, os.WriteFile(path, []byte("Repo persona."), 0o644))
	fromFile, err := FromFile(path)
	require.NoError(t, err)
	assert.Equal(t, "reviewer", fromFile.Name)
	assert.Empty(t, fromFile.DisplayName())
}

func TestFromRepo_OutsideARepository(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.MkdirAll(".bark", 0o755))
	require.NoError(t, os.WriteFile(RepoFile, []byte("Here."), 0o644))

	r, err := FromRepo(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "Here.", r.Prompt)
}

func TestGetEmbedded(t *testing.T) {
	got, err := GetEmbedded("Linus Torvalds")
	require.NoError(t, err)
	assert.Equal(t, "Linus Torvalds", got.Name)
	assert.NotEmpty(t, got.Prompt)

	_, err = GetEmbedded("Nobody")
	assert.EqualError(t, err, "reviewer 'Nobody' not found")
}

func TestDeleteAndRemoveDir(t *testing.T) {
	storage := t.TempDir()
	require.NoError(t, Config(storage, false))

	require.NoError(t, Delete(storage, "Yoda"))
	_, err := GetPath(storage, "Yoda")
	assert.ErrorIs(t, err, os.ErrNotExist)
	assert.Error(t, Delete(storage, "Yoda"))

	require.NoError(t, RemoveDir(storage))
	_, err = os.Stat(filepath.Join(storage, assetDirName))
	assert.ErrorIs(t, err, os.ErrNotExist)
}
