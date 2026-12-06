package reviewers

import (
	"context"
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ionut-t/bark/v2/internal/assets"
	"github.com/ionut-t/bark/v2/internal/git"
)

//go:embed prompts/*.md
var reviewers embed.FS

const assetDirName = "reviewers"

type Reviewer struct {
	Name   string
	Prompt string
	// Path is the file the reviewer was read from with FromFile, and ""
	// for a built-in or saved one.
	Path string
}

// DisplayName is the name a posted review shows for r: its name if it's a
// built-in or saved reviewer, and "" for one read from a file, whose name
// is only the file's (the repository's .bark/reviewer.md is "reviewer").
// The name is on one line, its whitespace runs made single spaces: a saved
// reviewer's file name can hold a line break, which would cut it short in
// the line the review action reads it from.
func (r Reviewer) DisplayName() string {
	if r.Path != "" {
		return ""
	}
	return strings.Join(strings.Fields(r.Name), " ")
}

func Config(storage string, reset bool) error {
	return assets.Config(assets.ConfigOptions{
		Storage:  storage,
		Reset:    reset,
		AssetDir: assetDirName,
		FromDir:  "prompts",
		EmbedFS:  reviewers,
	})
}

func Get(storage string) ([]Reviewer, error) {
	assetList, err := assets.GetAssets(storage, assetDirName)
	if err != nil {
		return nil, err
	}

	var reviewersList []Reviewer
	for _, asset := range assetList {
		reviewersList = append(reviewersList, Reviewer{Name: asset.Name, Prompt: asset.Prompt})
	}

	return reviewersList, nil
}

// Find returns the reviewer named name, ignoring case. If no name is equal
// to it, a reviewer whose name contains it is taken when it is the only one.
// When several names are equal to it, or none is and several contain it,
// Find fails and lists them.
func Find(name string, reviewersList []Reviewer) (*Reviewer, error) {
	var matches []Reviewer
	for _, reviewer := range reviewersList {
		if strings.EqualFold(reviewer.Name, name) {
			matches = append(matches, reviewer)
		}
	}
	if len(matches) == 0 {
		for _, reviewer := range reviewersList {
			if strings.Contains(strings.ToLower(reviewer.Name), strings.ToLower(name)) {
				matches = append(matches, reviewer)
			}
		}
	}
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("reviewer '%s' not found", name)
	case 1:
		return &matches[0], nil
	}
	names := make([]string, len(matches))
	for i, reviewer := range matches {
		names[i] = reviewer.Name
	}
	return nil, fmt.Errorf("reviewer '%s' matches several reviewers: %s", name, strings.Join(names, ", "))
}

func FromFile(path string) (*Reviewer, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("error reading reviewer file: %w", err)
	}
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	return &Reviewer{Name: name, Prompt: string(content), Path: path}, nil
}

// RepoFile is where a repository keeps its own reviewer, relative to the
// repository's root.
const RepoFile = ".bark/reviewer.md"

// FromRepo loads the reviewer kept in RepoFile at the root of the
// repository Bark runs in, or in the working directory outside one. An
// error matching os.ErrNotExist means there is none. Anything other than a
// regular file there is an error.
func FromRepo(ctx context.Context) (*Reviewer, error) {
	root, err := git.RepoRoot(ctx)
	if err != nil {
		root = "" // Outside a repository: the working directory.
	}
	path := filepath.Join(root, RepoFile)
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("error reading reviewer file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("error reading reviewer file: %s is not a file", path)
	}

	return FromFile(path)
}

func GetEmbedded(name string) (*Reviewer, error) {
	content, err := reviewers.ReadFile("prompts/" + name + ".md")
	if err != nil {
		return nil, fmt.Errorf("reviewer '%s' not found", name)
	}
	return &Reviewer{Name: name, Prompt: string(content)}, nil
}

func RemoveDir(storage string) error {
	return assets.RemoveAssetDir(storage, assetDirName)
}

func Delete(storage, name string) error {
	return assets.Delete(storage, assetDirName, name)
}

func GetPath(storage, name string) (string, error) {
	return assets.GetPath(storage, assetDirName, name)
}
