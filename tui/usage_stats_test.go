package tui

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/prices"
	"github.com/ionut-t/coffee/styles"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A dollar per million input tokens and two per million output tokens.
var testPricing = &prices.Pricing{Price: prices.Price{Input: 1, Output: 2}, Date: "2026-11-09"}

func TestRecordCheckUsageAddsTheCheckToTheReview(t *testing.T) {
	t.Parallel()

	m := &Model{pricing: testPricing, config: config.New("", config.Data{})}
	m.review.run, m.review.checking = 2, true
	m.recordUsage(llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000}, 0, true)

	m.recordCheckUsage(checkDoneMsg{
		run:            1,
		usage:          &llm.Usage{InputTokens: 1},
		checkDuration:  2 * time.Second,
		reviseDuration: time.Second,
		reviseErr:      errors.New("stale"),
	})
	assert.Nil(t, m.lastUsage.check, "a check for a restarted review is ignored")
	assert.Nil(t, m.lastUsage.rewrite)
	assert.Zero(t, m.lastUsage.checkDuration)
	assert.False(t, m.lastUsage.checkFailed)
	assert.Zero(t, m.lastUsage.rewriteDuration)
	assert.False(t, m.lastUsage.rewriteFailed)

	m.recordCheckUsage(checkDoneMsg{
		run:           2,
		usage:         &llm.Usage{InputTokens: 30_000, OutputTokens: 500, TotalTokens: 30_500},
		checkDuration: 4200 * time.Millisecond,
	})
	require.NotNil(t, m.lastUsage.check)
	assert.Equal(t, int64(30_000), m.lastUsage.check.InputTokens)
	assert.Equal(t, 4200*time.Millisecond, m.lastUsage.checkDuration)
	assert.False(t, m.lastUsage.checkFailed)
	assert.Nil(t, m.lastUsage.rewrite)
	assertCost(t, "$0.0430 (prices from 2026-11-09)", "review $0.0120, check $0.0310", m.lastUsage, testPricing)

	m.recordUsage(llm.Usage{InputTokens: 1_000, TotalTokens: 1_000}, 0, true)
	assert.Nil(t, m.lastUsage.check, "the next review starts without a check")
	assert.Nil(t, m.lastUsage.rewrite, "the next review starts without a rewrite")
	assert.Zero(t, m.lastUsage.checkDuration)
	assert.False(t, m.lastUsage.checkFailed)
	assert.Zero(t, m.lastUsage.rewriteDuration)
	assert.False(t, m.lastUsage.rewriteFailed)
	assertCost(t, "$0.0010 (prices from 2026-11-09)", "", m.lastUsage, testPricing)
}

// The verdict rewrite after the check is kept apart from the check, each
// call priced on its own: a long-context tier depends on one call's
// prompt, not on the two added up. A failed rewrite that still reported
// usage counts too.
func TestRecordCheckUsageAddsTheRewrite(t *testing.T) {
	t.Parallel()

	tiered := &prices.Pricing{
		Price: prices.Price{
			Rates: prices.Rates{Input: 1, Output: 2},
			Tiers: []prices.Tier{{Over: 30_000, Input: 10, Output: 20}},
		},
		Date: "2026-11-09",
	}

	t.Run("priced on its own under a long-context tier", func(t *testing.T) {
		t.Parallel()

		m := &Model{pricing: tiered, config: config.New("", config.Data{})}
		m.review.run, m.review.checking = 2, true
		m.recordUsage(llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000}, 0, true)

		m.recordCheckUsage(checkDoneMsg{
			run:         2,
			usage:       &llm.Usage{InputTokens: 29_500, OutputTokens: 500, TotalTokens: 30_000},
			reviseUsage: &llm.Usage{InputTokens: 800, OutputTokens: 40, TotalTokens: 840},
		})
		require.NotNil(t, m.lastUsage.check)
		require.NotNil(t, m.lastUsage.rewrite)
		assert.Equal(t, int64(29_500), m.lastUsage.check.InputTokens)
		assert.Equal(t, int64(800), m.lastUsage.rewrite.InputTokens)
		// check $0.0305 and rewrite $0.00088 priced on their own, neither
		// over the 30,000-token tier.
		assertCost(t, "$0.0434 (prices from 2026-11-09)", "review $0.0120, check $0.0305, verdict rewrite $0.0009", m.lastUsage, tiered)

		s := styles.New(true)
		got := renderUsageStats(m.lastUsage, s, 80)
		checkIdx := strings.Index(got, "Check:")
		rewriteIdx := strings.Index(got, "Rewrite:")
		require.Greater(t, checkIdx, -1)
		require.Greater(t, rewriteIdx, checkIdx, "Rewrite row sits under Check")
		assert.Contains(t, got, "29,500 input, 500 output tokens")
		assert.Contains(t, got, "800 input, 40 output tokens")
		assert.NotContains(t, got, "30,300 input")
	})

	t.Run("failed rewrite with usage still counts", func(t *testing.T) {
		t.Parallel()

		m := &Model{pricing: testPricing, config: config.New("", config.Data{})}
		m.review.run, m.review.checking = 2, true
		m.recordUsage(llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000}, 0, true)

		m.recordCheckUsage(checkDoneMsg{
			run:         2,
			usage:       &llm.Usage{InputTokens: 30_000, OutputTokens: 500, TotalTokens: 30_500},
			reviseUsage: &llm.Usage{InputTokens: 800, OutputTokens: 40, TotalTokens: 840},
			reviseErr:   errors.New("boom"),
		})
		require.NotNil(t, m.lastUsage.check)
		require.NotNil(t, m.lastUsage.rewrite)
		assertCost(t, "$0.0439 (prices from 2026-11-09)", "review $0.0120, check $0.0310, verdict rewrite $0.0009", m.lastUsage, testPricing)

		s := styles.New(true)
		got := renderUsageStats(m.lastUsage, s, 80)
		assert.Contains(t, got, "Rewrite:")
		assert.Contains(t, got, "800 input, 40 output tokens")
	})
}

func TestRenderUsageStatsShowsTheCheck(t *testing.T) {
	t.Parallel()

	s := styles.New(true)

	t.Run("without rewrite", func(t *testing.T) {
		t.Parallel()

		stats := &usageStats{
			usage:   llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000},
			check:   &llm.Usage{InputTokens: 30_000, OutputTokens: 500, TotalTokens: 30_500},
			pricing: testPricing,
		}
		got := renderUsageStats(stats, s, 80)
		assert.Contains(t, got, "Check:")
		assert.Contains(t, got, "30,000 input, 500 output tokens")
		assert.Contains(t, got, "$0.0430 (prices from 2026-11-09)")
		assert.Contains(t, got, "review $0.0120, check $0.0310")
		assert.NotContains(t, got, "Rewrite:")
		assert.NotContains(t, got, "verdict rewrite")
		assert.NotContains(t, got, "Total time:")

		stats.pricing = nil
		assert.NotContains(t, renderUsageStats(stats, s, 80), "Cost:")
	})

	t.Run("with rewrite", func(t *testing.T) {
		t.Parallel()

		stats := &usageStats{
			usage:   llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000},
			check:   &llm.Usage{InputTokens: 30_000, OutputTokens: 500, TotalTokens: 30_500},
			rewrite: &llm.Usage{InputTokens: 800, OutputTokens: 40, TotalTokens: 840},
			pricing: testPricing,
		}
		got := renderUsageStats(stats, s, 80)
		checkIdx := strings.Index(got, "Check:")
		rewriteIdx := strings.Index(got, "Rewrite:")
		require.Greater(t, checkIdx, -1)
		require.Greater(t, rewriteIdx, checkIdx, "Rewrite row sits under Check")
		assert.Contains(t, got, "30,000 input, 500 output tokens")
		assert.Contains(t, got, "800 input, 40 output tokens")
		assert.Contains(t, got, "$0.0439 (prices from 2026-11-09)")
		assert.Contains(t, got, "review $0.0120, check $0.0310, verdict rewrite $0.0009")

		// The overlay cuts the panel to the terminal's width: with every
		// part it still fits 80 columns.
		for line := range strings.SplitSeq(got, "\n") {
			assert.LessOrEqual(t, lipgloss.Width(line), 80, "line %q", line)
		}

		stats.pricing = nil
		withoutPrice := renderUsageStats(stats, s, 80)
		assert.NotContains(t, withoutPrice, "Cost:")
		assert.Contains(t, withoutPrice, "Rewrite:")
	})
}

// assertCost checks the "Cost:" and "Breakdown:" rows' values for stats.
func assertCost(t *testing.T, wantTotal, wantParts string, stats *usageStats, p *prices.Pricing) {
	t.Helper()

	copyStats := *stats
	copyStats.pricing = p
	total, parts := costSummary(&copyStats)
	assert.Equal(t, wantTotal, total)
	assert.Equal(t, wantParts, parts)
}

func TestOverlayCenter(t *testing.T) {
	base := strings.Repeat(strings.Repeat(".", 20)+"\n", 9) + strings.Repeat(".", 20)
	got := overlayCenter(base, "XX", 20, 10)

	lines := strings.Split(got, "\n")
	require.Len(t, lines, 10)
	assert.Equal(t, strings.Repeat(".", 9)+"XX"+strings.Repeat(".", 9), lines[4], "(10-1)/2 = row 4")
	assert.Equal(t, strings.Repeat(".", 20), lines[0])

	wide := overlayCenter(base, strings.Repeat("W", 50), 20, 10)
	for l := range strings.SplitSeq(wide, "\n") {
		assert.LessOrEqual(t, len(l), 20, "the modal is clamped to the width")
	}
}

func TestRenderUsageStatsShowsCacheUsage(t *testing.T) {
	t.Parallel()

	s := styles.New(true)

	t.Run("no cache usage renders no cache row or notes", func(t *testing.T) {
		t.Parallel()

		stats := &usageStats{
			usage:   llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000},
			check:   &llm.Usage{InputTokens: 30_000, OutputTokens: 500, TotalTokens: 30_500},
			rewrite: &llm.Usage{InputTokens: 800, OutputTokens: 40, TotalTokens: 840},
		}
		got := renderUsageStats(stats, s, 80)
		assert.NotContains(t, got, "Cache:")
		assert.NotContains(t, got, "Cached:")
		assert.NotContains(t, got, "cached")
		assert.NotContains(t, got, "cache write")
	})

	t.Run("primary cache read only", func(t *testing.T) {
		t.Parallel()

		stats := &usageStats{
			usage: llm.Usage{InputTokens: 12_000, CachedInputTokens: 10_000, OutputTokens: 500, TotalTokens: 12_500},
		}
		got := renderUsageStats(stats, s, 80)
		assert.Contains(t, got, "Cache:")
		assert.Contains(t, got, "10,000 read")
		assert.NotContains(t, got, "written")
	})

	t.Run("primary cache write only", func(t *testing.T) {
		t.Parallel()

		stats := &usageStats{
			usage: llm.Usage{InputTokens: 12_000, CacheWriteTokens: 12_000, OutputTokens: 500, TotalTokens: 12_500},
		}
		got := renderUsageStats(stats, s, 80)
		assert.Contains(t, got, "Cache:")
		assert.Contains(t, got, "12,000 written")
		assert.NotContains(t, got, "read")
	})

	t.Run("primary cache read and write", func(t *testing.T) {
		t.Parallel()

		stats := &usageStats{
			usage: llm.Usage{InputTokens: 12_500, CachedInputTokens: 2_000, CacheWriteTokens: 10_000, OutputTokens: 500, TotalTokens: 13_000},
		}
		got := renderUsageStats(stats, s, 80)
		assert.Contains(t, got, "Cache:")
		assert.Contains(t, got, "2,000 read, 10,000 written")
	})

	t.Run("check and rewrite inline cache notes stay within 80 columns", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name    string
			check   *llm.Usage
			rewrite *llm.Usage
			wants   []string
		}{
			{
				name:  "check read only",
				check: &llm.Usage{InputTokens: 30_000, CachedInputTokens: 28_000, OutputTokens: 500},
				wants: []string{"30,000 input (28,000 cached), 500 output tokens"},
			},
			{
				name:  "check write only",
				check: &llm.Usage{InputTokens: 30_000, CacheWriteTokens: 12_000, OutputTokens: 500},
				wants: []string{"30,000 input (12,000 cache write), 500 output tokens"},
			},
			{
				name:    "check read and write wraps cleanly and rewrite shows cached",
				check:   &llm.Usage{InputTokens: 30_000, CachedInputTokens: 28_000, CacheWriteTokens: 1_500, OutputTokens: 500},
				rewrite: &llm.Usage{InputTokens: 1_800, CachedInputTokens: 1_000, OutputTokens: 40},
				wants: []string{
					"30,000 input (28,000 cached, 1,500 cache write)",
					"500 output tokens",
					"1,800 input (1,000 cached), 40 output tokens",
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				stats := &usageStats{
					usage:   llm.Usage{InputTokens: 12_000, CacheWriteTokens: 12_000, OutputTokens: 500},
					check:   tc.check,
					rewrite: tc.rewrite,
					pricing: testPricing,
				}
				got := renderUsageStats(stats, s, 80)
				for _, want := range tc.wants {
					assert.Contains(t, got, want)
				}
				for line := range strings.SplitSeq(got, "\n") {
					assert.LessOrEqual(t, lipgloss.Width(line), 80, "line %q", line)
				}
			})
		}
	})

	t.Run("check inline cache wraps within a 60-column terminal without truncating output", func(t *testing.T) {
		t.Parallel()

		const narrowWidth = 60
		base := strings.Repeat(strings.Repeat(" ", narrowWidth)+"\n", 24) + strings.Repeat(" ", narrowWidth)

		cases := []struct {
			name  string
			check *llm.Usage
			wants []string
		}{
			{
				name:  "read only",
				check: &llm.Usage{InputTokens: 30_000, CachedInputTokens: 28_000, OutputTokens: 500},
				wants: []string{"30,000 input (28,000 cached)", "500 output tokens"},
			},
			{
				name:  "write only",
				check: &llm.Usage{InputTokens: 30_000, CacheWriteTokens: 12_000, OutputTokens: 500},
				wants: []string{"30,000 input (12,000 cache write)", "500 output tokens"},
			},
			{
				name:  "read and write",
				check: &llm.Usage{InputTokens: 30_000, CachedInputTokens: 28_000, CacheWriteTokens: 1_500, OutputTokens: 500},
				wants: []string{"30,000 input, 500 output tokens", "(28,000 cached, 1,500 cache write)"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				stats := &usageStats{
					usage: llm.Usage{InputTokens: 12_000, CacheWriteTokens: 12_000, OutputTokens: 500},
					check: tc.check,
				}
				modal := renderUsageStats(stats, s, narrowWidth)
				for line := range strings.SplitSeq(modal, "\n") {
					assert.LessOrEqual(t, lipgloss.Width(line), narrowWidth, "line %q", line)
				}

				overlaid := overlayCenter(base, modal, narrowWidth, 25)
				for _, want := range tc.wants {
					assert.Contains(t, overlaid, want)
				}
			})
		}
	})

	t.Run("sub-60-column terminals wrap primary cache and fallback call usage without clipping", func(t *testing.T) {
		t.Parallel()

		t.Run("50-column check read and write", func(t *testing.T) {
			t.Parallel()

			const width = 50
			base := strings.Repeat(strings.Repeat(" ", width)+"\n", 24) + strings.Repeat(" ", width)
			stats := &usageStats{
				usage: llm.Usage{InputTokens: 12_000, OutputTokens: 500},
				check: &llm.Usage{InputTokens: 30_000, CachedInputTokens: 28_000, CacheWriteTokens: 1_500, OutputTokens: 500},
			}
			modal := renderUsageStats(stats, s, width)
			for line := range strings.SplitSeq(modal, "\n") {
				assert.LessOrEqual(t, lipgloss.Width(line), width, "line %q", line)
			}

			overlaid := overlayCenter(base, modal, width, 25)
			for _, want := range []string{"30,000 input", "500 output tokens", "28,000 cached", "1,500 cache write"} {
				assert.Contains(t, overlaid, want)
			}
		})

		t.Run("44-column primary cache read and write", func(t *testing.T) {
			t.Parallel()

			const width = 44
			base := strings.Repeat(strings.Repeat(" ", width)+"\n", 24) + strings.Repeat(" ", width)
			stats := &usageStats{
				usage: llm.Usage{InputTokens: 400_000, CachedInputTokens: 280_000, CacheWriteTokens: 120_000, OutputTokens: 500},
			}
			modal := renderUsageStats(stats, s, width)
			for line := range strings.SplitSeq(modal, "\n") {
				assert.LessOrEqual(t, lipgloss.Width(line), width, "line %q", line)
			}

			overlaid := overlayCenter(base, modal, width, 25)
			for _, want := range []string{"280,000 read", "120,000 written"} {
				assert.Contains(t, overlaid, want)
			}
		})
	})
}

func TestRenderUsageStatsShowsProviderReportedCost(t *testing.T) {
	t.Parallel()

	s := styles.New(true)

	t.Run("single call without prices file", func(t *testing.T) {
		t.Parallel()

		stats := &usageStats{
			provider: "openrouter",
			model:    "qwen/qwen3-coder",
			usage:    llm.Usage{InputTokens: 1_000, OutputTokens: 200, TotalTokens: 1_200, Cost: new(0.0042)},
		}
		got := renderUsageStats(stats, s, 80)
		assert.Contains(t, got, "$0.0042")
		assert.NotContains(t, got, "prices from")
		assert.NotContains(t, got, "Breakdown:")
	})

	t.Run("review, check and rewrite without prices file", func(t *testing.T) {
		t.Parallel()

		stats := &usageStats{
			provider: "openrouter",
			model:    "qwen/qwen3-coder",
			usage:    llm.Usage{InputTokens: 1_000, OutputTokens: 200, TotalTokens: 1_200, Cost: new(0.012)},
			check:    &llm.Usage{InputTokens: 3_000, OutputTokens: 100, TotalTokens: 3_100, Cost: new(0.031)},
			rewrite:  &llm.Usage{InputTokens: 400, OutputTokens: 20, TotalTokens: 420, Cost: new(0.0009)},
		}
		got := renderUsageStats(stats, s, 80)
		assert.Contains(t, got, "$0.0439")
		assert.Contains(t, got, "review $0.0120, check $0.0310, verdict rewrite $0.0009")
		assert.NotContains(t, got, "prices from")
	})

	t.Run("free zero cost is shown", func(t *testing.T) {
		t.Parallel()

		stats := &usageStats{
			provider: "openrouter",
			model:    "qwen/qwen3-coder:free",
			usage:    llm.Usage{InputTokens: 1_000, OutputTokens: 200, TotalTokens: 1_200, Cost: new(0.0)},
		}
		got := renderUsageStats(stats, s, 80)
		assert.Contains(t, got, "$0.0000")
		assert.NotContains(t, got, "prices from")
	})
}

// Reasoning tokens show with the output they are part of (OpenAI,
// OpenRouter), or on a row of their own when they are outside it (Gemini);
// nothing shows when the provider doesn't count them (Anthropic).
func TestRenderUsageStatsShowsReasoningTokens(t *testing.T) {
	t.Parallel()

	s := styles.New(true)

	inOutput := renderUsageStats(&usageStats{
		usage: llm.Usage{InputTokens: 10_000, OutputTokens: 1_200, TotalTokens: 11_200, ReasoningTokens: 800},
		check: &llm.Usage{InputTokens: 30_000, OutputTokens: 500, TotalTokens: 30_500, ReasoningTokens: 300},
	}, s, 80)
	assert.Contains(t, inOutput, "1,200 tokens (800 reasoning)")
	assert.Contains(t, inOutput, "30,000 input, 500 output tokens (300 reasoning)")
	assert.NotContains(t, inOutput, "Thinking:")

	outside := renderUsageStats(&usageStats{
		usage: llm.Usage{InputTokens: 10_000, OutputTokens: 300, TotalTokens: 12_300, ReasoningTokens: 2_000},
		check: &llm.Usage{InputTokens: 30_000, OutputTokens: 500, TotalTokens: 31_500, ReasoningTokens: 1_000},
	}, s, 80)
	assert.Contains(t, outside, "Thinking:")
	assert.Contains(t, outside, "2,000 tokens")
	assert.Contains(t, outside, "30,000 input, 500 output tokens (+ 1,000 thinking)")
	assert.Less(t, strings.Index(outside, "Output:"), strings.Index(outside, "Thinking:"))
	assert.Less(t, strings.Index(outside, "Thinking:"), strings.Index(outside, "Total:"))

	unreported := renderUsageStats(&usageStats{
		usage: llm.Usage{InputTokens: 10_000, OutputTokens: 1_200, TotalTokens: 11_200},
	}, s, 80)
	assert.NotContains(t, unreported, "reasoning")
	assert.NotContains(t, unreported, "Thinking:")
}

// On a narrow screen the reasoning count moves to a line of its own rather
// than push the panel past the width it was given.
func TestRenderUsageStatsFitsReasoningInNarrowWidth(t *testing.T) {
	t.Parallel()

	got := renderUsageStats(&usageStats{
		provider: "openai",
		model:    "gpt-test",
		usage:    llm.Usage{InputTokens: 10_000, OutputTokens: 32_000, TotalTokens: 42_000, ReasoningTokens: 28_000},
		check:    &llm.Usage{InputTokens: 30_000, OutputTokens: 5_000, TotalTokens: 35_000, ReasoningTokens: 3_000},
	}, styles.New(true), 48)
	assert.Contains(t, got, "28,000 reasoning")
	assert.Contains(t, got, "3,000 reasoning")
	for line := range strings.SplitSeq(got, "\n") {
		assert.LessOrEqual(t, lipgloss.Width(line), 48, "line %q", line)
	}
}

func TestRenderUsageStatsTimeLabelsAndDurations(t *testing.T) {
	t.Parallel()

	s := styles.New(true)

	t.Run("review uses Review time label even without check", func(t *testing.T) {
		t.Parallel()

		m := Model{config: config.New("", config.Data{})}
		updated, _ := m.Update(streamChunkMsg{
			usage:    llm.Usage{InputTokens: 1_000, OutputTokens: 100, TotalTokens: 1_100},
			hasUsage: true,
		})
		m = updated.(Model)
		got := renderUsageStats(m.lastUsage, s, 80)
		assert.Contains(t, got, "Review time:")
		assert.NotContains(t, got, "Duration:")
		assert.NotContains(t, got, "Total time:")

		updated, _ = m.Update(streamCompleteMsg{
			usage:    llm.Usage{InputTokens: 1_000, OutputTokens: 100, TotalTokens: 1_100},
			hasUsage: true,
		})
		m = updated.(Model)
		got = renderUsageStats(m.lastUsage, s, 80)
		assert.Contains(t, got, "Review time:")
		assert.NotContains(t, got, "Duration:")
		assert.NotContains(t, got, "Total time:")
	})

	t.Run("commit and PR tasks keep Duration label", func(t *testing.T) {
		t.Parallel()

		for _, msg := range []any{
			commitResponseMsg{
				usage:    llm.Usage{InputTokens: 500, OutputTokens: 50, TotalTokens: 550},
				hasUsage: true,
				duration: 1200 * time.Millisecond,
			},
			prResponseMsg{
				usage:    llm.Usage{InputTokens: 500, OutputTokens: 50, TotalTokens: 550},
				hasUsage: true,
				duration: 2400 * time.Millisecond,
			},
		} {
			m := Model{config: config.New("", config.Data{})}
			updated, _ := m.Update(msg)
			m = updated.(Model)
			got := renderUsageStats(m.lastUsage, s, 80)
			assert.Contains(t, got, "Duration:")
			assert.NotContains(t, got, "Review time:")
			assert.NotContains(t, got, "Total time:")
		}
	})

	t.Run("check and rewrite durations render on their rows without altering review time", func(t *testing.T) {
		t.Parallel()

		stats := &usageStats{
			isReview:        true,
			duration:        8500 * time.Millisecond,
			usage:           llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000},
			check:           &llm.Usage{InputTokens: 30_000, OutputTokens: 500, TotalTokens: 30_500},
			checkDuration:   4200 * time.Millisecond,
			rewrite:         &llm.Usage{InputTokens: 800, OutputTokens: 40, TotalTokens: 840},
			rewriteDuration: 1500 * time.Millisecond,
			pricing:         testPricing,
		}
		got := renderUsageStats(stats, s, 80)
		assert.Contains(t, got, "Review time:")
		assert.Contains(t, got, "8.5s")
		assert.NotContains(t, got, "Duration:")
		assert.Contains(t, got, "30,000 input, 500 output tokens · 4.2s")
		assert.Contains(t, got, "800 input, 40 output tokens · 1.5s")
		assert.Contains(t, got, "Total time:")
		assert.Contains(t, got, "14.2s")

		rewriteIdx := strings.Index(got, "Rewrite:")
		totalTimeIdx := strings.Index(got, "Total time:")
		costIdx := strings.Index(got, "Cost:")
		require.Greater(t, rewriteIdx, -1)
		require.Greater(t, totalTimeIdx, rewriteIdx, "Total time sits after Rewrite")
		require.Greater(t, costIdx, totalTimeIdx, "Total time sits before Cost")
	})

	t.Run("timed-out and failed check or rewrite", func(t *testing.T) {
		t.Parallel()

		t.Run("timed-out check without usage shows duration and failed without breaking cost", func(t *testing.T) {
			t.Parallel()

			stats := &usageStats{
				isReview:      true,
				duration:      5 * time.Second,
				usage:         llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000},
				checkDuration: 3 * time.Minute,
				checkFailed:   true,
				pricing:       testPricing,
			}
			got := renderUsageStats(stats, s, 80)
			assert.Contains(t, got, "Check:")
			assert.Contains(t, got, "3m 0s (failed)")
			assert.Contains(t, got, "Total time:")
			assert.Contains(t, got, "3m 5s")
			assert.Contains(t, got, "Cost:")
			assert.Contains(t, got, "$0.0120")
		})

		t.Run("failed check with usage shows usage, duration, and failed", func(t *testing.T) {
			t.Parallel()

			stats := &usageStats{
				isReview:      true,
				duration:      5 * time.Second,
				usage:         llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000},
				check:         &llm.Usage{InputTokens: 30_000, OutputTokens: 500, TotalTokens: 30_500},
				checkDuration: 3 * time.Second,
				checkFailed:   true,
			}
			got := renderUsageStats(stats, s, 80)
			assert.Contains(t, got, "30,000 input, 500 output tokens · 3.0s (failed)")
		})

		t.Run("instant failure with no usage shows failed without 0s", func(t *testing.T) {
			t.Parallel()

			stats := &usageStats{
				isReview:      true,
				duration:      5 * time.Second,
				usage:         llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000},
				checkDuration: 2 * time.Millisecond,
				checkFailed:   true,
			}
			got := renderUsageStats(stats, s, 80)
			assert.Contains(t, got, "Check:")
			assert.Contains(t, got, "failed")
			assert.NotContains(t, got, "0ms")
			assert.NotContains(t, got, "(failed)")
			assert.NotContains(t, got, "Total time:")
		})

		t.Run("timed-out rewrite without usage shows duration and failed", func(t *testing.T) {
			t.Parallel()

			stats := &usageStats{
				isReview:        true,
				duration:        5 * time.Second,
				usage:           llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000},
				check:           &llm.Usage{InputTokens: 30_000, OutputTokens: 500, TotalTokens: 30_500},
				checkDuration:   2 * time.Second,
				rewriteDuration: 2 * time.Minute,
				rewriteFailed:   true,
			}
			got := renderUsageStats(stats, s, 80)
			assert.Contains(t, got, "Rewrite:")
			assert.Contains(t, got, "2m 0s (failed)")
		})

		t.Run("successful check without provider usage shows duration without failed", func(t *testing.T) {
			t.Parallel()

			stats := &usageStats{
				isReview:      true,
				duration:      5 * time.Second,
				usage:         llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000},
				checkDuration: 4200 * time.Millisecond,
			}
			got := renderUsageStats(stats, s, 80)
			assert.Contains(t, got, "Check:")
			assert.Contains(t, got, "4.2s")
			assert.NotContains(t, got, "(failed)")
		})
	})

	t.Run("durations with cache, reasoning, and failed stay within width", func(t *testing.T) {
		t.Parallel()

		for _, width := range []int{80, 48} {
			stats := &usageStats{
				isReview: true,
				provider: "openai",
				model:    "gpt-test",
				duration: 12 * time.Second,
				usage:    llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000},
				check: &llm.Usage{
					InputTokens:       30_000,
					CachedInputTokens: 28_000,
					OutputTokens:      500,
					ReasoningTokens:   300,
				},
				checkDuration: 4200 * time.Millisecond,
				checkFailed:   true,
				rewrite: &llm.Usage{
					InputTokens:     800,
					OutputTokens:    40,
					ReasoningTokens: 10,
				},
				rewriteDuration: 1500 * time.Millisecond,
				rewriteFailed:   true,
			}
			if width >= 80 {
				stats.pricing = testPricing
			}
			got := renderUsageStats(stats, s, width)
			assert.Contains(t, got, "4.2s")
			assert.Contains(t, got, "1.5s")
			assert.Contains(t, got, "(failed)")
			for line := range strings.SplitSeq(got, "\n") {
				assert.LessOrEqual(t, lipgloss.Width(line), width, "width %d line %q", width, line)
			}
		}
	})

	t.Run("total time agrees with rounded step durations", func(t *testing.T) {
		t.Parallel()

		stats := &usageStats{
			isReview:        true,
			duration:        8540 * time.Millisecond,
			usage:           llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000},
			check:           &llm.Usage{InputTokens: 30_000, OutputTokens: 500, TotalTokens: 30_500},
			checkDuration:   4240 * time.Millisecond,
			rewrite:         &llm.Usage{InputTokens: 800, OutputTokens: 40, TotalTokens: 840},
			rewriteDuration: 1540 * time.Millisecond,
		}
		got := renderUsageStats(stats, s, 80)
		assert.Contains(t, got, "Review time:")
		assert.Contains(t, got, "8.5s")
		assert.Contains(t, got, "30,000 input, 500 output tokens · 4.2s")
		assert.Contains(t, got, "800 input, 40 output tokens · 1.5s")
		assert.Contains(t, got, "Total time:")
		assert.Contains(t, got, "14.2s")
		assert.NotContains(t, got, "14.3s")
	})

	t.Run("review without usage isolates check stats from prior tasks", func(t *testing.T) {
		t.Parallel()

		t.Run("commit stats are not overwritten by subsequent review check", func(t *testing.T) {
			t.Parallel()

			m := Model{
				config:  config.New("", config.Data{}),
				pricing: testPricing,
			}
			updated, _ := m.Update(commitResponseMsg{
				usage:    llm.Usage{InputTokens: 500, OutputTokens: 50, TotalTokens: 550},
				hasUsage: true,
				duration: 1200 * time.Millisecond,
			})
			m = updated.(Model)

			updated, _ = m.Update(streamReadyMsg{startedAt: time.Now().Add(-2 * time.Second)})
			m = updated.(Model)
			m.review.run, m.review.checking = 1, true

			updated, _ = m.Update(streamCompleteMsg{hasUsage: false})
			m = updated.(Model)

			updated, _ = m.Update(checkDoneMsg{
				run:           1,
				usage:         &llm.Usage{InputTokens: 30_000, OutputTokens: 500},
				checkDuration: 4200 * time.Millisecond,
			})
			m = updated.(Model)

			require.NotNil(t, m.lastUsage)
			assert.True(t, m.lastUsage.isReview)
			assert.True(t, m.lastUsage.noUsage)

			got := renderUsageStats(m.lastUsage, s, 80)
			assert.NotContains(t, got, "500 tokens")
			assert.NotContains(t, got, "Input:")
			assert.NotContains(t, got, "Cost:")
			assert.Contains(t, got, "Review time:")
			assert.Contains(t, got, "Check:")
			assert.Contains(t, got, "30,000 input, 500 output tokens · 4.2s")
			assert.Contains(t, got, "Total time:")
		})

		t.Run("previous review stats are not mutated by restarted review without usage", func(t *testing.T) {
			t.Parallel()

			m := Model{
				config:  config.New("", config.Data{}),
				pricing: testPricing,
			}
			updated, _ := m.Update(streamReadyMsg{startedAt: time.Now().Add(-3 * time.Second)})
			m = updated.(Model)
			m.review.run = 1
			updated, _ = m.Update(streamCompleteMsg{
				usage:    llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000},
				hasUsage: true,
			})
			m = updated.(Model)

			// Restarted review (run 2) reports no usage.
			updated, _ = m.Update(streamReadyMsg{startedAt: time.Now()})
			m = updated.(Model)
			m.review.run, m.review.checking = 2, true

			m.recordCheckUsage(checkDoneMsg{
				run:           2,
				usage:         &llm.Usage{InputTokens: 25_000, OutputTokens: 400},
				checkDuration: 4200 * time.Millisecond,
			})

			require.NotNil(t, m.lastUsage)
			assert.True(t, m.lastUsage.noUsage)

			got := renderUsageStats(m.lastUsage, s, 80)
			assert.NotContains(t, got, "10,000")
			assert.NotContains(t, got, "Cost:")
			assert.Contains(t, got, "25,000 input, 400 output tokens · 4.2s")
		})

		t.Run("nil lastUsage still records check usage and duration", func(t *testing.T) {
			t.Parallel()

			m := Model{
				config:  config.New("", config.Data{}),
				pricing: testPricing,
			}
			m.review.run, m.review.checking = 1, true

			m.recordCheckUsage(checkDoneMsg{
				run:           1,
				usage:         &llm.Usage{InputTokens: 30_000, OutputTokens: 500},
				checkDuration: 4200 * time.Millisecond,
			})

			require.NotNil(t, m.lastUsage)
			got := renderUsageStats(m.lastUsage, s, 80)
			assert.Contains(t, got, "Check:")
			assert.Contains(t, got, "30,000 input, 500 output tokens · 4.2s")
			assert.NotContains(t, got, "Input:")
			assert.NotContains(t, got, "Output:")
			assert.NotContains(t, got, "Total:")
			assert.NotContains(t, got, "Cost:")
			assert.NotContains(t, got, "Review time:")
			assert.NotContains(t, got, "Total time:")
		})

		t.Run("instant check failure with nil lastUsage records Check failed", func(t *testing.T) {
			t.Parallel()

			m := Model{
				config:  config.New("", config.Data{}),
				pricing: testPricing,
			}
			m.review.run, m.review.checking = 1, true

			m.recordCheckUsage(checkDoneMsg{
				run:           1,
				err:           errors.New("boom"),
				checkDuration: 2 * time.Millisecond,
			})

			require.NotNil(t, m.lastUsage)
			got := renderUsageStats(m.lastUsage, s, 80)
			assert.Contains(t, got, "Check:")
			assert.Contains(t, got, "failed")
			assert.NotContains(t, got, "0ms")
			assert.NotContains(t, got, "(failed)")
			assert.NotContains(t, got, "Cost:")
			assert.NotContains(t, got, "Review time:")
			assert.NotContains(t, got, "Total time:")
		})

		t.Run("streamChunkMsg usage followed by empty streamCompleteMsg preserves review usage and updates duration", func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				m := Model{
					config:  config.New("", config.Data{}),
					pricing: testPricing,
				}
				updated, _ := m.Update(streamReadyMsg{startedAt: time.Now()})
				m = updated.(Model)
				m.review.run = 1

				time.Sleep(8 * time.Second)
				updated, _ = m.Update(streamChunkMsg{
					usage:    llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000},
					hasUsage: true,
				})
				m = updated.(Model)

				time.Sleep(4 * time.Second)
				updated, _ = m.Update(streamCompleteMsg{hasUsage: false})
				m = updated.(Model)

				require.NotNil(t, m.lastUsage)
				assert.False(t, m.lastUsage.noUsage)
				assert.Equal(t, int64(10_000), m.lastUsage.usage.InputTokens)
				assert.Equal(t, 12*time.Second, m.lastUsage.duration)

				got := renderUsageStats(m.lastUsage, s, 80)
				assert.Contains(t, got, "12.0s")
				assert.NotContains(t, got, "8.0s")
			})
		})
	})
}
