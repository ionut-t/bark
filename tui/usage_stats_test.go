package tui

import (
	"strings"
	"testing"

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
	m.recordUsage(llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000}, 0)

	m.recordCheckUsage(checkDoneMsg{run: 1, usage: &llm.Usage{InputTokens: 1}})
	assert.Nil(t, m.lastUsage.check, "a check for a restarted review is ignored")

	m.recordCheckUsage(checkDoneMsg{run: 2, usage: &llm.Usage{InputTokens: 30_000, OutputTokens: 500, TotalTokens: 30_500}})
	if assert.Len(t, m.lastUsage.check, 1) {
		assert.Equal(t, int64(30_000), m.lastUsage.check[0].InputTokens)
	}
	assert.Equal(t, "$0.0430: review $0.0120, check $0.0310 (prices from 2026-11-09)", costSummary(m.lastUsage, testPricing))

	m.recordUsage(llm.Usage{InputTokens: 1_000, TotalTokens: 1_000}, 0)
	assert.Nil(t, m.lastUsage.check, "the next review starts without a check")
	assert.Equal(t, "$0.0010 (prices from 2026-11-09)", costSummary(m.lastUsage, testPricing))
}

// The verdict rewrite after the check counts as part of the check, each
// call priced on its own: a long-context tier depends on one call's
// prompt, not on the two added up.
func TestRecordCheckUsageAddsTheRewrite(t *testing.T) {
	t.Parallel()

	tiered := &prices.Pricing{
		Price: prices.Price{
			Rates: prices.Rates{Input: 1, Output: 2},
			Tiers: []prices.Tier{{Over: 30_000, Input: 10, Output: 20}},
		},
		Date: "2026-11-09",
	}

	m := &Model{pricing: tiered, config: config.New("", config.Data{})}
	m.review.run, m.review.checking = 2, true
	m.recordUsage(llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000}, 0)

	m.recordCheckUsage(checkDoneMsg{
		run:         2,
		usage:       &llm.Usage{InputTokens: 29_500, OutputTokens: 500, TotalTokens: 30_000},
		reviseUsage: &llm.Usage{InputTokens: 800, OutputTokens: 40, TotalTokens: 840},
	})
	require.Len(t, m.lastUsage.check, 2)
	assert.Equal(t, "$0.0434: review $0.0120, check $0.0314 (prices from 2026-11-09)", costSummary(m.lastUsage, tiered),
		"check $0.0305 plus rewrite $0.00088, neither over the 30,000-token tier")

	s := styles.New(true)
	assert.Contains(t, renderUsageStats(m.lastUsage, s), "30,300 input, 540 output tokens")
}

func TestRenderUsageStatsShowsTheCheck(t *testing.T) {
	t.Parallel()

	s := styles.New(true)
	stats := &usageStats{
		usage:   llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 11_000},
		check:   []llm.Usage{{InputTokens: 30_000, OutputTokens: 500, TotalTokens: 30_500}},
		pricing: testPricing,
	}
	got := renderUsageStats(stats, s)
	assert.Contains(t, got, "30,000 input, 500 output tokens")
	assert.Contains(t, got, "review $0.0120, check $0.0310")

	stats.pricing = nil
	assert.NotContains(t, renderUsageStats(stats, s), "Cost:")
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
