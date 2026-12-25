package tui

import (
	"os"
	"path/filepath"
	"testing"

	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A model that failed to load its assets has no list. Bubble Tea still sends
// it messages, starting with the window size.
func TestAssetsModel_LoadErrorSurvivesMessages(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		assetType AssetType
	}{
		{name: "reviewers", assetType: AssetReviewer},
		{name: "instructions", assetType: AssetInstruction},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// A storage directory without the assets directory in it.
			m := NewAssetsModel(t.TempDir(), tt.assetType, AssetActionEdit, "true")
			require.Error(t, m.error)

			var model tea.Model = m
			for _, msg := range []tea.Msg{
				tea.WindowSizeMsg{Width: 80, Height: 24},
				lightBackground,
				tea.FocusMsg{},
			} {
				require.NotPanics(t, func() { model, _ = model.Update(msg) }, "%T", msg)
			}

			got := model.(AssetsModel)
			assert.Contains(t, got.View().Content, m.error.Error())

			// Any key leaves the screen.
			_, cmd := got.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			require.NotNil(t, cmd)
			assert.Equal(t, tea.Quit(), cmd())
		})
	}
}

// deleteReviewersModel is a delete list of the reviewers Ada, Bob and Bobby,
// and the directory with their files.
func deleteReviewersModel(t *testing.T) (AssetsModel, string) {
	t.Helper()

	storage := t.TempDir()
	dir := filepath.Join(storage, "reviewers")
	require.NoError(t, os.Mkdir(dir, 0o755))
	for _, name := range []string{"Ada", "Bob", "Bobby"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".md"), []byte("prompt"), 0o644))
	}

	m := NewAssetsModel(storage, AssetReviewer, AssetActionDelete, "true")
	require.NoError(t, m.error)
	require.Len(t, m.list.Items(), 3)

	return m, dir
}

// typeAssetsFilter opens the filter and types text, applying the matches the
// list computes in the background.
func typeAssetsFilter(t *testing.T, m AssetsModel, text string) AssetsModel {
	t.Helper()

	model, _ := m.Update(keyPress('/'))
	for _, r := range text {
		var cmd tea.Cmd
		model, cmd = model.Update(keyPress(r))
		matches, ok := findMsg[list.FilterMatchesMsg](cmdMsgs(t, cmd))
		require.True(t, ok, "typing %q filters the list", r)
		model, _ = model.Update(matches)
	}

	got := model.(AssetsModel)
	require.Equal(t, list.Filtering, got.list.FilterState())

	return got
}

// assertNothingDeleted checks that dir has all of deleteReviewersModel's files.
func assertNothingDeleted(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	assert.Equal(t, []string{"Ada.md", "Bob.md", "Bobby.md"}, names)
}

// While a filter is being typed, Enter and Esc belong to the filter: they
// must not delete the highlighted asset or leave the screen.
func TestAssetsModel_KeysWhileFiltering(t *testing.T) {
	t.Parallel()

	t.Run("enter applies the filter, a second enter deletes", func(t *testing.T) {
		t.Parallel()

		m, dir := deleteReviewersModel(t)
		m = typeAssetsFilter(t, m, "bob")

		model, _ := m.Update(keyEnter)
		m = model.(AssetsModel)
		assertNothingDeleted(t, dir)
		assert.False(t, m.abort)
		assert.Equal(t, list.FilterApplied, m.list.FilterState())

		selected := m.list.SelectedItem().(item).title
		_, cmd := m.Update(keyEnter)
		assert.NoFileExists(t, filepath.Join(dir, selected+".md"))
		assert.Equal(t, tea.Quit(), runCmd(t, cmd))
	})

	t.Run("enter with no match clears the filter", func(t *testing.T) {
		t.Parallel()

		m, dir := deleteReviewersModel(t)
		m = typeAssetsFilter(t, m, "zz")

		var model tea.Model
		require.NotPanics(t, func() { model, _ = m.Update(keyEnter) })
		assert.Equal(t, list.Unfiltered, model.(AssetsModel).list.FilterState())
		assertNothingDeleted(t, dir)
	})

	t.Run("esc cancels the filter", func(t *testing.T) {
		t.Parallel()

		m, _ := deleteReviewersModel(t)
		m = typeAssetsFilter(t, m, "bob")

		model, _ := m.Update(keyEsc)
		m = model.(AssetsModel)
		assert.False(t, m.abort, "still open")
		assert.Equal(t, list.Unfiltered, m.list.FilterState())

		model, cmd := m.Update(keyEsc)
		assert.True(t, model.(AssetsModel).abort, "without a filter, esc leaves")
		assert.Equal(t, tea.Quit(), runCmd(t, cmd))
	})

	t.Run("ctrl+c quits", func(t *testing.T) {
		t.Parallel()

		m, _ := deleteReviewersModel(t)
		m = typeAssetsFilter(t, m, "bob")

		model, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
		assert.True(t, model.(AssetsModel).abort)
		assert.Equal(t, tea.Quit(), runCmd(t, cmd))
	})
}

// The matches arrive after the key press that asked for them, so Enter can
// apply the filter first and the list then becomes empty.
func TestAssetsModel_EnterOnAppliedFilterWithNoMatches(t *testing.T) {
	t.Parallel()

	m, dir := deleteReviewersModel(t)
	m = typeAssetsFilter(t, m, "b")
	m.list.SetFilterState(list.FilterApplied)

	model, _ := m.Update(list.FilterMatchesMsg{})
	m = model.(AssetsModel)
	require.Nil(t, m.list.SelectedItem())

	require.NotPanics(t, func() { model, _ = m.Update(keyEnter) })
	assert.False(t, model.(AssetsModel).abort)
	assertNothingDeleted(t, dir)
}

// Filter results arrive after the key presses that asked for them, in any
// order, so the highlighted asset can belong to an older filter text.
func TestAssetsModel_EnterIgnoresStaleMatches(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// deliver passes on the results for "b" and "bz".
		deliver func(m tea.Model, b, bz tea.Msg) tea.Model
	}{
		{
			name: "latest results not in yet",
			deliver: func(m tea.Model, b, _ tea.Msg) tea.Model {
				m, _ = m.Update(b)
				return m
			},
		},
		{
			name: "older results arrive last",
			deliver: func(m tea.Model, b, bz tea.Msg) tea.Model {
				m, _ = m.Update(bz)
				m, _ = m.Update(b)
				return m
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			m, dir := deleteReviewersModel(t)
			model, _ := m.Update(keyPress('/'))
			model, cmdB := model.Update(keyPress('b'))
			model, cmdBZ := model.Update(keyPress('z'))

			b, ok := findMsg[list.FilterMatchesMsg](cmdMsgs(t, cmdB))
			require.True(t, ok)
			bz, ok := findMsg[list.FilterMatchesMsg](cmdMsgs(t, cmdBZ))
			require.True(t, ok)

			model = tt.deliver(model, b, bz)
			model, _ = model.Update(keyEnter)

			applied := model.(AssetsModel).list
			require.Equal(t, list.FilterApplied, applied.FilterState())
			require.Equal(t, "bz", applied.FilterValue())
			require.NotNil(t, applied.SelectedItem(), "an old match is still highlighted")

			model, _ = model.Update(keyEnter)
			assert.False(t, model.(AssetsModel).abort)
			assertNothingDeleted(t, dir)
		})
	}
}
