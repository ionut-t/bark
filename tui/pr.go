package tui

import (
	"context"
	"errors"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/coffee/styles"
	editor "github.com/ionut-t/goeditor"
)

var prLoadingMessages = [...]string{
	"Crafting PR description that's more than 'see title'...",
	"Writing something better than 'updated code'...",
	"Avoiding the dreaded 'WIP' description...",
	"Resisting 'small fix' and 'minor changes'...",
	"Actually describing what changed this time...",
	"Making your changes sound more impressive...",

	"Filling out that PR template you always skip...",
	"Adding context future you will thank you for...",
	"Ticking all the boxes literally and figuratively...",
	"Writing 'What changed' vs 'What you meant to change'...",
	"Documenting what you actually did vs what you said you'd do...",

	"Preparing to add 'screenshots later'...",
	"Generating 'before/after' you'll definitely forget to add...",
	"Remembering you should include a demo GIF...",
	"Making note to add video walkthrough (spoiler: you won't)...",

	"Preparing for inevitable 'can you add tests?'...",
	"Getting ready for 'what about edge cases?'...",
	"Anticipating 'did you consider...' comments...",
	"Pre-emptively addressing reviewer concerns...",
	"Writing description that answers questions before they're asked...",

	"Explaining why 500 lines changed in package-lock.json...",
	"Justifying that one line change that took 3 hours...",
	"Describing your refactoring journey briefly...",
	"Summarising that rabbit hole you went down...",
	"Converting your commit history into coherent narrative...",

	"Checking if this is actually breaking...",
	"Assessing blast radius of your changes...",
	"Documenting the database migrations you hope work...",
	"Noting backwards compatibility (fingers crossed)...",
	"Listing what could possibly go wrong...",

	"Making 2 weeks of work sound simple...",
	"Condensing your pain into a few paragraphs...",
	"Summarising that debugging nightmare concisely...",
	"Explaining why this took so long...",
	"Describing the journey, not just the destination...",

	"Listing tests you definitely ran...",
	"Documenting manual testing steps...",
	"Noting that you tested it on your machine...",
	"Preparing 'tested locally, works fine' statement...",
	"Adding checklist of things that should be tested...",

	"Linking to that Jira ticket somewhere...",
	"Finding related PRs from 6 months ago...",
	"Mentioning dependencies and blockers...",
	"Noting which issue this closes...",
	"Cross-referencing all the things...",

	"Making your hacky solution sound architectural...",
	"Converting 'I tried stuff until it worked' to technical prose...",
	"Framing emergency fixes as strategic improvements...",
	"Turning technical debt into 'future optimisations'...",
	"Adding professional gloss to your chaos...",

	"Preparing for the 'needs more context' comment...",
	"Getting ready for 'can you explain this part?'...",
	"Anticipating 'what's the motivation here?'...",
	"Pre-answering the obvious questions...",
	"Making it reviewer-friendly...",

	"Writing better than 'merge main into feature'...",
	"Explaining why you force-pushed 12 times...",
	"Justifying those 200+ file changes...",
	"Describing what's in those mysterious commits...",
	"Making your branch name make sense...",

	"Hoping CI passes this time...",
	"Preparing deployment notes just in case...",
	"Adding rollback instructions (better safe than sorry)...",
	"Noting environment-specific considerations...",
	"Warning about potential deployment gotchas...",

	"Writing description for PR description generator...",
	"Describing the indescribable...",
	"Meta-documenting your documentation...",
	"Making recursion make sense...",
	"Explaining the explainer...",

	"Crafting description that gets quick approval...",
	"Writing for reviewers who skim...",
	"Making it obvious you did your homework...",
	"Adding context for people who weren't in the planning meeting...",
	"Documenting for teammates across timezones...",

	"Summarising elegantly...",
	"Being comprehensive yet concise...",
	"Adding all the details...",
	"Making it scannable...",
	"Capturing the essence...",
	"Explaining clearly...",
	"Documenting thoroughly...",

	"Putting the kettle on for the reviewers...",
	"Writing it nicely so nobody tuts...",
	"Adding 'sorry for the massive PR' to the top...",
	"Politely asking for a review, cap in hand...",
	"Queueing your PR behind eighteen others...",
	"Pretending this was the plan all along...",
	"Turning a right old faff into a tidy summary...",
	"Describing your dog's dinner of a branch diplomatically...",
	"Making 'it's a bit fiddly' sound like a design decision...",
	"Bribing reviewers with imaginary biscuits...",
	"Translating 'it works, don't touch it' into British understatement...",
	"Hoping nobody asks 'why not just...?'...",
	"Labelling this 'quick win' with a straight face...",
	"Promising the follow-up PR will tidy things up, honest...",
}

type prResponseMsg struct {
	message  string
	error    error
	usage    llm.Usage
	hasUsage bool
	duration time.Duration
	// truncated is true when the model stopped at its output limit.
	truncated bool
}

type prModel struct {
	editor       editor.Model
	promptEditor editor.Model
	loading      bool
	loader       loader
	llm          llm.LLM
	error        error
	system       string
	prompt       string
	showPrompt   bool
	styles       styles.Styles
}

func newPRModel(llm llm.LLM, width, height int) prModel {
	textEditor := newEditor(width, height)
	textEditor.SetExtraHighlightedContextLines(300)
	textEditor.Focus()
	textEditor.SetMoveAcrossLines(true)
	textEditor.SetWriteFunc(writeFile)

	promptEditor := newPromptEditor(width, height)
	promptEditor.SetWriteFunc(writeFile)

	return prModel{
		editor:       textEditor,
		promptEditor: promptEditor,
		loader:       newLoader(),
		loading:      true,
		llm:          llm,
	}
}

func (m *prModel) setStyles(s styles.Styles, isDarkMode bool) {
	m.styles = s
	setEditorStyles(s, isDarkMode, &m.editor, &m.promptEditor)
	m.loader.SetStyles(s)
}

func (m *prModel) setContent(system, prompt string) {
	m.system = system
	m.prompt = prompt
	m.promptEditor.SetContent(promptPreview(system, prompt))
}

func (m *prModel) showRelativeLineNumbers(enabled bool) {
	m.editor.ShowRelativeLineNumbers(enabled)
	m.promptEditor.ShowRelativeLineNumbers(enabled)
}

// editors returns the editor on screen and the other one.
func (m *prModel) editors() (visible, hidden *editor.Model) {
	if m.showPrompt {
		return &m.promptEditor, &m.editor
	}

	return &m.editor, &m.promptEditor
}

// displayUsedModel shows model in the status line, and cut, if not nil: the
// description covers only part of the change.
func (m *prModel) displayUsedModel(model string, cut *git.DiffCut) {
	args := []string{model + " "}
	if cut != nil {
		args = []string{cut.Short(), model + " "}
	}

	m.editor.StatusLineFunc = createEditorStatusLine(args...)
	m.promptEditor.StatusLineFunc = m.editor.StatusLineFunc
}

func (m *prModel) setSize(width, height int) {
	m.editor.SetSize(width, height)
	m.promptEditor.SetSize(width, height)
}

func (m prModel) Init() tea.Cmd {
	return nil
}

func (m *prModel) startPRDescriptionGeneration(ctx context.Context) tea.Cmd {
	m.error = nil
	m.loading = true

	return tea.Batch(
		m.loader.Continue(prLoadingMessages[:]),
		getPRMessage(ctx, m.llm, m.system, m.prompt),
	)
}

func (m prModel) Update(msg tea.Msg) (prModel, tea.Cmd) {
	visible, hidden := m.editors()

	switch msg := msg.(type) {
	case spinner.TickMsg, loaderMessageMsg:
		var cmd tea.Cmd
		m.loader, cmd = m.loader.Update(msg)
		return m, cmd

	case prResponseMsg:
		m.loading = false
		m.loader.Stop()

		if msg.error != nil {
			// Check if it's a context cancellation - don't show as error
			if errors.Is(msg.error, context.Canceled) {
				m.error = nil
				return m, nil
			}
			m.error = msg.error
			return m, nil
		}

		m.editor.SetContent(msg.message + "\n\n")
		if msg.truncated {
			return m, dispatchTruncatedWarning(&m.editor, "PR description")
		}

	case editor.QuitMsg:
		return m, tea.Quit

	case editor.SaveMsg:
		return m, handleSaveMsgSuccess(visible, msg)

	case editor.ErrorMsg:
		return m, handleEditorError(visible, msg)

	case editor.SearchResultsMsg:
		if len(msg.Positions) == 0 {
			return m, dispatchNoSearchResultsError(visible)
		}

	case tea.KeyMsg:
		if m.loading || m.error != nil {
			return m, nil
		}

		switch msg.String() {
		case "tab":
			if visible.IsNormalMode() {
				m.showPrompt = !m.showPrompt
				return m, nil
			}
		}
	}

	cmd := updateEditors(msg, visible, hidden)

	return m, cmd
}

func (m prModel) View() string {
	if m.loading {
		return lipgloss.NewStyle().Padding(2).Render(m.loader.View())
	}

	if m.error != nil {
		err := styles.Wrap(80, m.styles.Error.Render("Error: "+m.error.Error()))
		return m.styles.Subtext0.Render(
			lipgloss.JoinVertical(
				lipgloss.Left,
				"\n\n",
				err,
				"\n",
				"Press r to retry",
			),
		)
	}

	visible, _ := m.editors()

	return visible.View()
}

func getPRMessage(ctx context.Context, llm llm.LLM, system, prompt string) tea.Cmd {
	return func() tea.Msg {
		start := time.Now()
		resp, err := llm.Generate(ctx, system, prompt)
		msg := prResponseMsg{
			message:   resp.Content,
			error:     err,
			duration:  time.Since(start),
			truncated: resp.Truncated,
		}
		if resp.Usage != nil {
			msg.usage = *resp.Usage
			msg.hasUsage = true
		}
		return msg
	}
}
