package tui

import (
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/prices"
	"github.com/ionut-t/coffee/styles"
)

type usageStats struct {
	usage     llm.Usage
	provider  string
	model     string
	duration  time.Duration
	isReview  bool
	noUsage   bool
	reviewSeq int
	reviewRun int
	// check is the usage of the check that followed a review, or nil.
	check         *llm.Usage
	checkDuration time.Duration
	checkFailed   bool
	// rewrite is the usage of the intro and verdict rewrite after the check,
	// or nil if no rewrite call was made.
	rewrite         *llm.Usage
	rewriteDuration time.Duration
	rewriteFailed   bool
	// pricing, if not nil, adds the calls' cost.
	pricing *prices.Pricing
}

func overlayCenter(base, modal string, width, height int) string {
	// Clamp the modal so it can never widen the compositor canvas past the
	// terminal, which would cause line wrapping on narrow windows.
	modal = lipgloss.NewStyle().MaxWidth(width).MaxHeight(height).Render(modal)

	x := max(0, (width-lipgloss.Width(modal))/2)
	y := max(0, (height-lipgloss.Height(modal))/2)
	c := lipgloss.NewCompositor(
		lipgloss.NewLayer(base),
		lipgloss.NewLayer(modal).X(x).Y(y).Z(1),
	)
	return c.Render()
}

func renderUsageStats(stats *usageStats, s styles.Styles, width int) string {
	if stats == nil {
		content := s.Text.Render("No LLM usage recorded yet.")
		content += "\n\n" + s.Subtext0.Render("esc/ctrl+t to close")

		return lipgloss.NewStyle().
			Padding(1, 2).
			Border(lipgloss.RoundedBorder()).
			BorderForeground(s.Primary.GetForeground()).
			Render(content)
	}

	if width <= 0 {
		width = defaultStatsWidth
	}
	valueWidth := width - modalChromeWidth

	title := s.Primary.Bold(true).Render("LLM Usage")

	// Calculate rounded duration (to nearest 10ms)
	d := prices.RoundDuration(stats.duration)

	labelStyle := s.Subtext0.Width(15)
	valueStyle := s.Text

	row := func(label, value string) string {
		return lipgloss.JoinHorizontal(lipgloss.Top, labelStyle.Render(label), valueStyle.Render(value))
	}

	rows := []string{
		title,
		"",
		row("Provider:", stats.provider),
		row("Model:", stats.model),
	}
	if !stats.noUsage {
		rows = append(rows, row("Input:", prices.FormatTokens(stats.usage.InputTokens)+" tokens"))
		if cache := formatCacheCounts(stats.usage, "read", "written", valueWidth); cache != "" {
			rows = append(rows, row("Cache:", cache))
		}
		// Reasoning tokens show with the output that counts them (OpenAI,
		// OpenRouter), or on a row of their own (Gemini's thinking, outside it).
		output := prices.FormatTokens(stats.usage.OutputTokens) + " tokens"
		reasoning, inOutput := stats.usage.Reasoning()
		if reasoning > 0 && inOutput {
			output = appendFitting(output, "("+prices.FormatTokens(reasoning)+" reasoning)", valueWidth)
		}
		rows = append(rows, row("Output:", output))
		if reasoning > 0 && !inOutput {
			rows = append(rows, row("Thinking:", prices.FormatTokens(reasoning)+" tokens"))
		}
		rows = append(rows, row("Total:", prices.FormatTokens(stats.usage.TotalTokens)+" tokens"))
	}

	checkRow := formatFollowupCall(stats.check, stats.checkDuration, stats.checkFailed, valueWidth)
	rewriteRow := formatFollowupCall(stats.rewrite, stats.rewriteDuration, stats.rewriteFailed, valueWidth)

	timeLabel := "Duration:"
	if stats.isReview || checkRow != "" || rewriteRow != "" {
		timeLabel = "Review time:"
	}

	if !stats.noUsage || d > 0 {
		rows = append(rows, row(timeLabel, prices.FormatDuration(d)))
	}
	if checkRow != "" {
		rows = append(rows, row("Check:", checkRow))
	}
	if rewriteRow != "" {
		rows = append(rows, row("Rewrite:", rewriteRow))
	}

	checkDur := prices.RoundDuration(stats.checkDuration)
	rewriteDur := prices.RoundDuration(stats.rewriteDuration)
	if !stats.noUsage || d > 0 {
		if checkDur > 0 || rewriteDur > 0 {
			rows = append(rows, row("Total time:", prices.FormatDuration(prices.RoundDuration(d+checkDur+rewriteDur))))
		}
	} else if checkDur > 0 && rewriteDur > 0 {
		rows = append(rows, row("Total time:", prices.FormatDuration(prices.RoundDuration(checkDur+rewriteDur))))
	}
	if total, parts := costSummary(stats); total != "" {
		rows = append(rows, row("Cost:", total))
		if parts != "" {
			rows = append(rows, row("Breakdown:", parts))
		}
	}
	rows = append(rows, "", s.Subtext0.Render("esc/ctrl+t to close"))
	content := lipgloss.JoinVertical(lipgloss.Left, rows...)

	return lipgloss.NewStyle().
		Padding(1, 2).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(s.Primary.GetForeground()).
		Render(content)
}

// costSummary is the cost of the calls, with the date of the prices when a
// prices file was used, and what each part cost: the review, its check and
// any verdict rewrite; "" for a review alone. Two rows, so the panel stays
// narrow enough for an 80-column terminal. Returns ("", "") if any call
// lacks a cost.
func costSummary(stats *usageStats) (total, parts string) {
	if stats.noUsage {
		return "", ""
	}

	p := stats.pricing
	review, usedPricing, ok := callCost(stats.usage, p)
	if !ok {
		return "", ""
	}

	usd := review
	items := []string{"review " + prices.FormatUSD(review)}

	if stats.check != nil {
		c, fromPricing, ok := callCost(*stats.check, p)
		if !ok {
			return "", ""
		}
		usedPricing = usedPricing || fromPricing
		usd += c
		items = append(items, "check "+prices.FormatUSD(c))
	}

	if stats.rewrite != nil {
		r, fromPricing, ok := callCost(*stats.rewrite, p)
		if !ok {
			return "", ""
		}
		usedPricing = usedPricing || fromPricing
		usd += r
		items = append(items, "verdict rewrite "+prices.FormatUSD(r))
	}

	from := ""
	if usedPricing && p != nil {
		from = " (prices from " + p.Date + ")"
	}
	if stats.check == nil && stats.rewrite == nil {
		return prices.FormatUSD(usd) + from, ""
	}

	return prices.FormatUSD(usd) + from, strings.Join(items, ", ")
}

// callCost returns u's cost in USD: from u.Cost when the provider reported
// it, or else from p when non-nil (each call on its own: a long-context
// tier depends on one call's prompt).
func callCost(u llm.Usage, p *prices.Pricing) (usd float64, fromPricing, ok bool) {
	if u.Cost != nil {
		return *u.Cost, false, true
	}
	if p != nil {
		return p.Cost(u), true, true
	}
	return 0, false, false
}

const (
	defaultStatsWidth = 80
	// modalChromeWidth is the border (2), horizontal padding (4), and
	// 15-column label that sit alongside each row value.
	modalChromeWidth = 21
)

func formatCacheCounts(u llm.Usage, readLabel, writeLabel string, maxWidth int) string {
	var parts []string
	if u.CachedInputTokens > 0 {
		parts = append(parts, prices.FormatTokens(u.CachedInputTokens)+" "+readLabel)
	}
	if u.CacheWriteTokens > 0 {
		parts = append(parts, prices.FormatTokens(u.CacheWriteTokens)+" "+writeLabel)
	}

	joined := strings.Join(parts, ", ")
	if len(parts) > 1 && len(joined) > maxWidth {
		return strings.Join(parts, "\n")
	}
	return joined
}

func formatFollowupCall(u *llm.Usage, dur time.Duration, failed bool, maxWidth int) string {
	d := prices.RoundDuration(dur)

	var s string
	switch {
	case u != nil:
		s = formatCallUsage(*u, maxWidth)
		if d > 0 {
			s = appendWithSep(s, " · ", prices.FormatDuration(d), maxWidth)
		}
	case d > 0:
		s = prices.FormatDuration(d)
	case failed:
		return "failed"
	default:
		return ""
	}

	if failed {
		s = appendFitting(s, "(failed)", maxWidth)
	}

	return s
}

func formatCallUsage(u llm.Usage, maxWidth int) string {
	baseIn := prices.FormatTokens(u.InputTokens) + " input"
	out := prices.FormatTokens(u.OutputTokens) + " output tokens"
	return withThinking(callIO(u, baseIn, out, maxWidth), u, maxWidth)
}

// withThinking ends a call's usage with the tokens it spent thinking, when
// the provider counts them, on the last line if they fit.
func withThinking(s string, u llm.Usage, maxWidth int) string {
	reasoning, inOutput := u.Reasoning()
	switch {
	case reasoning > 0 && inOutput:
		return appendFitting(s, "("+prices.FormatTokens(reasoning)+" reasoning)", maxWidth)
	case reasoning > 0:
		return appendFitting(s, "(+ "+prices.FormatTokens(reasoning)+" thinking)", maxWidth)
	}
	return s
}

// appendFitting adds detail to the last line of s when the line stays
// within maxWidth, or on a line of its own otherwise.
func appendFitting(s, detail string, maxWidth int) string {
	return appendWithSep(s, " ", detail, maxWidth)
}

// appendWithSep adds sep+detail to the last line of s when the line stays
// within maxWidth, or puts detail on a line of its own otherwise.
func appendWithSep(s, sep, detail string, maxWidth int) string {
	last := s[strings.LastIndex(s, "\n")+1:]
	if lipgloss.Width(last)+lipgloss.Width(sep)+lipgloss.Width(detail) <= maxWidth {
		return s + sep + detail
	}

	return s + "\n" + detail
}

// callIO lays out a call's input, cache and output counts within maxWidth.
func callIO(u llm.Usage, baseIn, out string, maxWidth int) string {
	io := baseIn + ", " + out
	if len(io) > maxWidth {
		io = baseIn + "\n" + out
	}

	cache := formatCacheCounts(u, "cached", "cache write", maxWidth)
	if cache == "" {
		return io
	}

	if !strings.Contains(cache, "\n") {
		in := baseIn + " (" + cache + ")"
		single := in + ", " + out
		if len(single) <= maxWidth {
			return single
		}
		if len(in) <= maxWidth {
			return in + "\n" + out
		}
		if len(cache)+2 <= maxWidth {
			return io + "\n(" + cache + ")"
		}
	}

	return io + "\n" + cache
}
