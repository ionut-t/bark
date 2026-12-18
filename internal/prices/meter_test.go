package prices

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeLLM answers every call with usage, streamed in two chunks with the
// usage on the last one, as the providers do.
type fakeLLM struct {
	usage *llm.Usage
	err   error
}

func (f fakeLLM) Generate(context.Context, string, string) (llm.Response, error) {
	return llm.Response{Content: "ok", Usage: f.usage}, f.err
}

func (f fakeLLM) Stream(context.Context, string, string) (<-chan llm.Response, <-chan error) {
	out := make(chan llm.Response, 2)
	errc := make(chan error, 1)
	out <- llm.Response{Content: "o"}
	out <- llm.Response{Content: "k", Usage: f.usage}
	close(out)
	if f.err != nil {
		errc <- f.err
	}
	close(errc)
	return out, errc
}

// A dollar per million input tokens and two per million output tokens.
var testPricing = &Pricing{Price: Price{Input: 1, Output: 2}, Date: "2026-11-09"}

func TestMeterCountsGenerateAndStream(t *testing.T) {
	t.Parallel()

	usage := &llm.Usage{InputTokens: 1_000, OutputTokens: 500, TotalTokens: 1_500}
	m := NewMeter(fakeLLM{usage: usage}, testPricing)

	resp, err := m.Generate(context.Background(), "s", "p")
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Content)
	m.Mark("review")

	out, errc := m.Stream(context.Background(), "s", "p")
	var content string
	for r := range out {
		content += r.Content
	}
	require.NoError(t, <-errc)
	assert.Equal(t, "ok", content)
	// The stream's cost is counted before its channel closes.
	usd, calls := m.Total()
	assert.Equal(t, 2, calls)
	assert.InDelta(t, 0.004, usd, 1e-12)
	m.Mark("check")

	assert.Equal(t, "cost $0.0040: review $0.0020, check $0.0020 (prices from 2026-11-09)", m.Summary())
}

func TestMeterSummary(t *testing.T) {
	t.Parallel()

	usage := &llm.Usage{InputTokens: 1_000, OutputTokens: 500, TotalTokens: 1_500}

	m := NewMeter(fakeLLM{usage: usage}, testPricing)
	assert.Empty(t, m.Summary(), "no calls, no cost")
	m.Mark("check")
	assert.Empty(t, m.Summary(), "a step without calls isn't a part")

	_, _ = m.Generate(context.Background(), "s", "p")
	m.Mark("commit")
	assert.Equal(t, "cost $0.0020 (prices from 2026-11-09)", m.Summary(), "one step shows no parts")

	_, _ = m.Generate(context.Background(), "s", "p")
	assert.Equal(t, "cost $0.0040: commit $0.0020, other $0.0020 (prices from 2026-11-09)", m.Summary(),
		"calls after the last mark are shown as other")
}

func TestMeterCountsFailedCallsWithUsage(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")
	m := NewMeter(fakeLLM{usage: &llm.Usage{InputTokens: 1_000, TotalTokens: 1_000}, err: boom}, testPricing)
	_, err := m.Generate(context.Background(), "s", "p")
	require.ErrorIs(t, err, boom)

	m2 := NewMeter(fakeLLM{err: boom}, testPricing)
	_, _ = m2.Generate(context.Background(), "s", "p")

	_, calls := m.Total()
	assert.Equal(t, 1, calls, "a failed call that reported usage was billed")
	_, calls = m2.Total()
	assert.Equal(t, 0, calls, "a call without usage isn't counted")
}

func TestNilMeter(t *testing.T) {
	t.Parallel()

	var m *Meter
	m.Mark("review")
	assert.Empty(t, m.Summary())
	assert.Empty(t, m.CacheSummary())
	assert.Empty(t, m.TimeSummary())
	assert.Nil(t, m.Pricing())
	assert.Nil(t, m.Cost())
	usd, calls := m.Total()
	assert.Zero(t, usd)
	assert.Zero(t, calls)
}

// Cost is Summary's figures as data: the total, each marked step's part
// (and "other" for calls after the last mark), and the prices' date.
func TestMeterCost(t *testing.T) {
	t.Parallel()

	usage := &llm.Usage{InputTokens: 1_000, OutputTokens: 500, TotalTokens: 1_500}
	m := NewMeter(fakeLLM{usage: usage}, testPricing)
	assert.Nil(t, m.Cost(), "no calls, no cost")

	_, _ = m.Generate(context.Background(), "s", "p")
	m.Mark("review")
	_, _ = m.Generate(context.Background(), "s", "p")
	m.Mark("check")
	_, _ = m.Generate(context.Background(), "s", "p")

	assert.Equal(t, &Cost{USD: 0.006, Calls: 3, Steps: []Step{
		{Name: "review", USD: 0.002}, {Name: "check", USD: 0.002}, {Name: "other", USD: 0.002},
	}, PricesDate: "2026-11-09"}, m.Cost())
}

// Sums of float prices are rounded to a millionth of a dollar, so JSON
// shows 0.3, not 0.30000000000000004.
func TestMeterCostRounds(t *testing.T) {
	t.Parallel()

	m := NewMeter(fakeLLM{usage: &llm.Usage{InputTokens: 100_000, TotalTokens: 100_000}}, testPricing)
	for range 3 {
		_, _ = m.Generate(context.Background(), "s", "p")
	}
	m.Mark("review")
	c := m.Cost()
	require.NotNil(t, c)
	assert.Equal(t, 0.3, c.USD, "exact: it is rounded")
	assert.Equal(t, 0.3, c.Steps[0].USD)
}

// sharingLLM is a fakeLLM that takes a shared prompt (see llm.Sharer).
type sharingLLM struct{ fakeLLM }

func (sharingLLM) SharesPrompts() bool { return true }

func (s sharingLLM) GenerateShared(context.Context, string, string, string) (llm.Response, error) {
	return llm.Response{Content: "ok", Usage: s.usage}, s.err
}

func TestMeterCountsGenerateShared(t *testing.T) {
	m := NewMeter(sharingLLM{fakeLLM{usage: &llm.Usage{InputTokens: 1_000_000, OutputTokens: 500_000}}}, testPricing)
	require.True(t, llm.SharesPrompts(m))
	_, err := llm.GenerateShared(context.Background(), m, "s", "shared", "p")
	require.NoError(t, err)
	assert.InDelta(t, 2.0, m.total, 1e-9)
	assert.False(t, llm.SharesPrompts(NewMeter(fakeLLM{}, testPricing)))
}

type seqLLM struct {
	usages []*llm.Usage
	i      int
}

func (s *seqLLM) Generate(context.Context, string, string) (llm.Response, error) {
	u := s.usages[s.i]
	s.i++
	return llm.Response{Content: "ok", Usage: u}, nil
}

func (s *seqLLM) Stream(context.Context, string, string) (<-chan llm.Response, <-chan error) {
	u := s.usages[s.i]
	s.i++
	out := make(chan llm.Response, 2)
	errc := make(chan error, 1)
	out <- llm.Response{Content: "o"}
	out <- llm.Response{Content: "k", Usage: u}
	close(out)
	close(errc)
	return out, errc
}

type seqSharingLLM struct{ *seqLLM }

func (seqSharingLLM) SharesPrompts() bool { return true }

func (s seqSharingLLM) GenerateShared(ctx context.Context, system, shared, prompt string) (llm.Response, error) {
	return s.Generate(ctx, system, prompt)
}

func TestMeterCacheSummary(t *testing.T) {
	t.Parallel()

	t.Run("no calls or no cache usage", func(t *testing.T) {
		t.Parallel()

		m := NewMeter(fakeLLM{usage: &llm.Usage{InputTokens: 10_000, OutputTokens: 500}}, testPricing)
		assert.Empty(t, m.CacheSummary())

		_, err := m.Generate(context.Background(), "s", "p")
		require.NoError(t, err)
		m.Mark("review")
		assert.Empty(t, m.CacheSummary())
	})

	t.Run("single step read, write, and both", func(t *testing.T) {
		t.Parallel()

		mRead := NewMeter(fakeLLM{usage: &llm.Usage{InputTokens: 12_000, CachedInputTokens: 10_000}}, testPricing)
		_, _ = mRead.Generate(context.Background(), "s", "p")
		mRead.Mark("commit")
		assert.Equal(t, "cache: read 10,000 of 12,000 input tokens", mRead.CacheSummary())

		mWrite := NewMeter(fakeLLM{usage: &llm.Usage{InputTokens: 12_000, CacheWriteTokens: 12_000}}, testPricing)
		_, _ = mWrite.Generate(context.Background(), "s", "p")
		mWrite.Mark("review")
		assert.Equal(t, "cache: wrote 12,000 input tokens", mWrite.CacheSummary())

		mBoth := NewMeter(fakeLLM{usage: &llm.Usage{InputTokens: 12_500, CachedInputTokens: 2_000, CacheWriteTokens: 10_000}}, testPricing)
		_, _ = mBoth.Generate(context.Background(), "s", "p")
		mBoth.Mark("review")
		assert.Equal(t, "cache: read 2,000 of 12,500, wrote 10,000 input tokens", mBoth.CacheSummary())
	})

	t.Run("multi-step write then read", func(t *testing.T) {
		t.Parallel()

		client := &seqLLM{usages: []*llm.Usage{
			{InputTokens: 12_000, CacheWriteTokens: 12_000, OutputTokens: 500},
			{InputTokens: 14_000, CachedInputTokens: 12_000, OutputTokens: 200},
		}}
		m := NewMeter(client, testPricing)

		_, _ = m.Generate(context.Background(), "s", "p")
		m.Mark("review")
		_, _ = m.Generate(context.Background(), "s", "p")
		m.Mark("check")

		assert.Equal(t, "cache: review wrote 12,000; check read 12,000 of 14,000 input tokens", m.CacheSummary())
	})

	t.Run("multi-step with miss keeps active step name and omits zero-cache steps", func(t *testing.T) {
		t.Parallel()

		client := &seqLLM{usages: []*llm.Usage{
			{InputTokens: 12_000, CacheWriteTokens: 12_000},
			{InputTokens: 14_000},
			{InputTokens: 800},
		}}
		m := NewMeter(client, testPricing)

		_, _ = m.Generate(context.Background(), "s", "p")
		m.Mark("review")
		_, _ = m.Generate(context.Background(), "s", "p")
		m.Mark("check")
		_, _ = m.Generate(context.Background(), "s", "p")
		m.Mark("verdict rewrite")

		assert.Equal(t, "cache: review wrote 12,000 input tokens", m.CacheSummary())
	})

	t.Run("trailing unmarked other step, stream, and GenerateShared", func(t *testing.T) {
		t.Parallel()

		client := seqSharingLLM{&seqLLM{usages: []*llm.Usage{
			{InputTokens: 12_500, CachedInputTokens: 2_000, CacheWriteTokens: 10_000},
			{InputTokens: 14_000, CachedInputTokens: 12_000},
			{InputTokens: 2_000, CachedInputTokens: 1_500},
		}}}
		m := NewMeter(client, testPricing)

		out, errc := m.Stream(context.Background(), "s", "p")
		for range out {
		}
		require.NoError(t, <-errc)
		m.Mark("review")

		_, err := llm.GenerateShared(context.Background(), m, "s", "shared", "p")
		require.NoError(t, err)
		m.Mark("check")

		_, err = m.Generate(context.Background(), "s", "p")
		require.NoError(t, err)

		assert.Equal(t, "cache: review read 2,000 of 12,500, wrote 10,000; check read 12,000 of 14,000; other read 1,500 of 2,000 input tokens", m.CacheSummary())
	})

	t.Run("unpriced meter tracks cache without cost", func(t *testing.T) {
		t.Parallel()

		client := &seqLLM{usages: []*llm.Usage{
			{InputTokens: 12_000, CacheWriteTokens: 12_000, OutputTokens: 500},
			{InputTokens: 14_000, CachedInputTokens: 12_000, OutputTokens: 200},
		}}
		m := NewMeter(client, nil)

		_, _ = m.Generate(context.Background(), "s", "p")
		m.Mark("review")
		_, _ = m.Generate(context.Background(), "s", "p")
		m.Mark("check")

		assert.Nil(t, m.Pricing())
		assert.Nil(t, m.Cost())
		assert.Empty(t, m.Summary())
		usd, calls := m.Total()
		assert.Zero(t, usd)
		assert.Zero(t, calls)
		assert.Equal(t, "cache: review wrote 12,000; check read 12,000 of 14,000 input tokens", m.CacheSummary())
	})
}

func TestMeterProviderReportedCost(t *testing.T) {
	t.Parallel()

	t.Run("single step without prices file omits prices date", func(t *testing.T) {
		t.Parallel()

		m := NewMeter(fakeLLM{usage: &llm.Usage{InputTokens: 100, OutputTokens: 20, Cost: new(0.0015)}}, nil)
		_, err := m.Generate(context.Background(), "s", "p")
		require.NoError(t, err)
		m.Mark("review")

		assert.Equal(t, "cost $0.0015", m.Summary())
		c := m.Cost()
		require.NotNil(t, c)
		assert.Empty(t, c.PricesDate)

		raw, err := json.Marshal(c)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "pricesDate")
	})

	t.Run("multi-step sums provider costs", func(t *testing.T) {
		t.Parallel()

		client := &seqLLM{usages: []*llm.Usage{
			{InputTokens: 100, OutputTokens: 20, Cost: new(0.0123)},
			{InputTokens: 200, OutputTokens: 30, Cost: new(0.0111)},
		}}
		m := NewMeter(client, nil)

		_, err := m.Generate(context.Background(), "s", "p")
		require.NoError(t, err)
		m.Mark("review")
		_, err = m.Generate(context.Background(), "s", "p")
		require.NoError(t, err)
		m.Mark("check")

		assert.Equal(t, "cost $0.0234: review $0.0123, check $0.0111", m.Summary())
		usd, calls := m.Total()
		assert.Equal(t, 2, calls)
		assert.InDelta(t, 0.0234, usd, 1e-12)
	})

	t.Run("free model zero cost is still reported", func(t *testing.T) {
		t.Parallel()

		m := NewMeter(fakeLLM{usage: &llm.Usage{InputTokens: 100, OutputTokens: 20, Cost: new(0.0)}}, nil)
		_, err := m.Generate(context.Background(), "s", "p")
		require.NoError(t, err)
		m.Mark("review")

		assert.Equal(t, "cost $0.0000", m.Summary())
		usd, calls := m.Total()
		assert.Equal(t, 1, calls)
		assert.Zero(t, usd)
	})

	t.Run("missing cost on one call omits total", func(t *testing.T) {
		t.Parallel()

		client := &seqLLM{usages: []*llm.Usage{
			{InputTokens: 100, OutputTokens: 20, Cost: new(0.01)},
			{InputTokens: 200, OutputTokens: 30},
		}}
		m := NewMeter(client, nil)

		_, err := m.Generate(context.Background(), "s", "p")
		require.NoError(t, err)
		m.Mark("review")
		_, err = m.Generate(context.Background(), "s", "p")
		require.NoError(t, err)
		m.Mark("check")

		assert.Nil(t, m.Cost())
		assert.Empty(t, m.Summary())
		usd, calls := m.Total()
		assert.Zero(t, usd)
		assert.Zero(t, calls)
	})

	t.Run("provider cost takes precedence over pricing", func(t *testing.T) {
		t.Parallel()

		m := NewMeter(fakeLLM{usage: &llm.Usage{InputTokens: 1_000_000, OutputTokens: 500_000, Cost: new(0.0042)}}, testPricing)
		_, err := m.Generate(context.Background(), "s", "p")
		require.NoError(t, err)
		m.Mark("review")

		assert.Equal(t, "cost $0.0042", m.Summary())
	})

	t.Run("successful call with nil usage withholds incomplete total", func(t *testing.T) {
		t.Parallel()

		client := &seqLLM{usages: []*llm.Usage{
			{InputTokens: 100, OutputTokens: 20, Cost: new(0.01)},
			nil,
			nil,
		}}
		m := NewMeter(client, nil)

		_, err := m.Generate(context.Background(), "s", "p")
		require.NoError(t, err)
		m.Mark("review")

		_, err = m.Generate(context.Background(), "s", "p")
		require.NoError(t, err)
		m.Mark("check")

		out, errc := m.Stream(context.Background(), "s", "p")
		for range out {
		}
		require.NoError(t, <-errc)
		m.Mark("rewrite")

		assert.Nil(t, m.Cost())
		assert.Empty(t, m.Summary())
		usd, calls := m.Total()
		assert.Zero(t, usd)
		assert.Zero(t, calls)
	})
}

type timedCall struct {
	delay   time.Duration
	content string
	usage   *llm.Usage
	err     error
}

type timedSeqLLM struct {
	calls []timedCall
	i     int
}

func (s *timedSeqLLM) next(ctx context.Context) timedCall {
	c := s.calls[s.i]
	s.i++
	if c.delay > 0 {
		select {
		case <-time.After(c.delay):
		case <-ctx.Done():
			return timedCall{err: ctx.Err()}
		}
	}
	return c
}

func (s *timedSeqLLM) Generate(ctx context.Context, _, _ string) (llm.Response, error) {
	c := s.next(ctx)
	if c.err != nil {
		return llm.Response{Usage: c.usage}, c.err
	}
	return llm.Response{Content: "ok", Usage: c.usage}, nil
}

func (s *timedSeqLLM) SharesPrompts() bool { return true }

func (s *timedSeqLLM) GenerateShared(ctx context.Context, _, _, _ string) (llm.Response, error) {
	return s.Generate(ctx, "", "")
}

func (s *timedSeqLLM) Stream(ctx context.Context, _, _ string) (<-chan llm.Response, <-chan error) {
	out := make(chan llm.Response, 1)
	errc := make(chan error, 1)

	go func() {
		defer close(out)
		defer close(errc)
		c := s.next(ctx)
		if c.content != "" {
			out <- llm.Response{Content: c.content, Usage: c.usage}
			if c.err != nil {
				errc <- c.err
			}
			return
		}
		if c.err != nil {
			errc <- c.err
			return
		}
		out <- llm.Response{Content: "ok", Usage: c.usage}
	}()

	return out, errc
}

func TestMeterTimeSummary(t *testing.T) {
	t.Parallel()

	t.Run("no calls or instant calls return empty", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			client := &timedSeqLLM{calls: []timedCall{
				{delay: 2 * time.Millisecond, usage: &llm.Usage{InputTokens: 100, OutputTokens: 10}},
			}}
			m := NewMeter(client, testPricing)
			assert.Empty(t, m.TimeSummary())

			_, err := m.Generate(context.Background(), "s", "p")
			require.NoError(t, err)
			m.Mark("review")
			assert.Empty(t, m.TimeSummary())
		})
	})

	t.Run("single call formats without step prefix", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			client := &timedSeqLLM{calls: []timedCall{
				{delay: 8500 * time.Millisecond, usage: &llm.Usage{InputTokens: 100, OutputTokens: 10}},
			}}
			m := NewMeter(client, testPricing)

			_, err := m.Generate(context.Background(), "s", "p")
			require.NoError(t, err)
			m.Mark("review")

			assert.Equal(t, "time 8.5s", m.TimeSummary())
		})
	})

	t.Run("single failed call without usage shows failed without billing", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			client := &timedSeqLLM{calls: []timedCall{
				{delay: 3 * time.Minute, err: context.DeadlineExceeded},
			}}
			m := NewMeter(client, testPricing)

			_, err := m.Generate(context.Background(), "s", "p")
			require.Error(t, err)
			m.Mark("review")

			assert.Equal(t, "time 3m 0s (failed)", m.TimeSummary())
			usd, calls := m.Total()
			assert.Zero(t, usd)
			assert.Zero(t, calls)
			assert.Nil(t, m.Cost())
		})
	})

	t.Run("multiple steps via Stream, GenerateShared, and Generate", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			u := &llm.Usage{InputTokens: 1_000, OutputTokens: 100}
			client := &timedSeqLLM{calls: []timedCall{
				{delay: 8500 * time.Millisecond, usage: u},
				{delay: 4200 * time.Millisecond, usage: u},
				{delay: 1500 * time.Millisecond, usage: u},
			}}
			m := NewMeter(client, testPricing)

			out, errc := m.Stream(context.Background(), "s", "p")
			for range out {
			}
			require.NoError(t, <-errc)
			m.Mark("review")

			_, err := m.GenerateShared(context.Background(), "s", "shared", "p")
			require.NoError(t, err)
			m.Mark("check")

			_, err = m.Generate(context.Background(), "s", "p")
			require.NoError(t, err)
			m.Mark("verdict rewrite")

			assert.Equal(t, "time 14.2s: review 8.5s, check 4.2s, verdict rewrite 1.5s", m.TimeSummary())
		})
	})

	t.Run("failed check with nil usage preserves review cost and shows failed step", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			client := &timedSeqLLM{calls: []timedCall{
				{delay: 8500 * time.Millisecond, usage: &llm.Usage{InputTokens: 1_000, OutputTokens: 500}},
				{delay: 3 * time.Minute, err: context.DeadlineExceeded},
			}}
			m := NewMeter(client, testPricing)

			_, err := m.Generate(context.Background(), "s", "p")
			require.NoError(t, err)
			m.Mark("review")

			_, err = m.Generate(context.Background(), "s", "p")
			require.Error(t, err)
			m.Mark("check")

			assert.Equal(t, "time 3m 9s: review 8.5s, check 3m 0s (failed)", m.TimeSummary())
			assert.Equal(t, "cost $0.0020 (prices from 2026-11-09)", m.Summary())
			require.NotNil(t, m.Cost())
		})
	})

	t.Run("retried step clears failure when final call succeeds", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			client := &timedSeqLLM{calls: []timedCall{
				{delay: time.Second, err: errors.New("transient")},
				{delay: 2 * time.Second, usage: &llm.Usage{InputTokens: 1_000, OutputTokens: 100}},
			}}
			m := NewMeter(client, testPricing)

			_, _ = m.Generate(context.Background(), "s", "p")
			_, err := m.Generate(context.Background(), "s", "p")
			require.NoError(t, err)
			m.Mark("check")

			assert.Equal(t, "time 3.0s", m.TimeSummary())
		})
	})

	t.Run("trailing unmarked call renders as other and empty mark is omitted", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			u := &llm.Usage{InputTokens: 100, OutputTokens: 10}
			client := &timedSeqLLM{calls: []timedCall{
				{delay: 2 * time.Second, usage: u},
				{delay: time.Second, usage: u},
			}}
			m := NewMeter(client, testPricing)

			_, err := m.Generate(context.Background(), "s", "p")
			require.NoError(t, err)
			m.Mark("review")
			m.Mark("verdict rewrite")

			_, err = m.Generate(context.Background(), "s", "p")
			require.NoError(t, err)

			assert.Equal(t, "time 3.0s: review 2.0s, other 1.0s", m.TimeSummary())
		})
	})

	t.Run("stream that fails after yielding content is marked failed", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name  string
			usage *llm.Usage
		}{
			{name: "without usage", usage: nil},
			{name: "with usage", usage: &llm.Usage{InputTokens: 1_000, OutputTokens: 500}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				synctest.Test(t, func(t *testing.T) {
					boom := errors.New("connection reset")
					client := &timedSeqLLM{calls: []timedCall{
						{
							delay:   1200 * time.Millisecond,
							content: "partial",
							usage:   tc.usage,
							err:     boom,
						},
					}}
					m := NewMeter(client, testPricing)

					out, errc := m.Stream(context.Background(), "s", "p")
					for range out {
					}
					require.ErrorIs(t, <-errc, boom)
					m.Mark("review")

					assert.Equal(t, "time 1.2s (failed)", m.TimeSummary())
					if tc.usage == nil {
						usd, calls := m.Total()
						assert.Zero(t, usd)
						assert.Zero(t, calls)
						assert.Nil(t, m.Cost())
					}
				})
			})
		}
	})

	t.Run("total agrees with rounded step durations", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			u := &llm.Usage{InputTokens: 100, OutputTokens: 10}
			client := &timedSeqLLM{calls: []timedCall{
				{delay: 8540 * time.Millisecond, usage: u},
				{delay: 4240 * time.Millisecond, usage: u},
				{delay: 1540 * time.Millisecond, usage: u},
			}}
			m := NewMeter(client, testPricing)

			_, err := m.Generate(context.Background(), "s", "p")
			require.NoError(t, err)
			m.Mark("review")

			_, err = m.Generate(context.Background(), "s", "p")
			require.NoError(t, err)
			m.Mark("check")

			_, err = m.Generate(context.Background(), "s", "p")
			require.NoError(t, err)
			m.Mark("verdict rewrite")

			assert.Equal(t, "time 14.2s: review 8.5s, check 4.2s, verdict rewrite 1.5s", m.TimeSummary())
		})
	})

	t.Run("idle provider finishes when context is cancelled", func(t *testing.T) {
		t.Parallel()

		t.Run("preserves earlier provider error", func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				boom := errors.New("stream stalled after error")
				client := stalledStreamLLM{err: boom, errDelay: time.Second}
				m := NewMeter(client, testPricing)

				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go func() {
					time.Sleep(2 * time.Second)
					cancel()
				}()

				out, errc := m.Stream(ctx, "s", "p")
				for range out {
				}
				require.ErrorIs(t, <-errc, boom)
				m.Mark("review")

				assert.Equal(t, "time 2.0s (failed)", m.TimeSummary())
			})
		})

		t.Run("reports context cancellation when idle without error", func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				m := NewMeter(stalledStreamLLM{}, testPricing)

				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go func() {
					time.Sleep(2 * time.Second)
					cancel()
				}()

				out, errc := m.Stream(ctx, "s", "p")
				for range out {
				}
				require.ErrorIs(t, <-errc, context.Canceled)
				m.Mark("review")

				assert.Equal(t, "time 2.0s (failed)", m.TimeSummary())
			})
		})
	})

	t.Run("stream error is recorded before becoming visible on errc", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			boom := errors.New("boom")
			client := &timedSeqLLM{calls: []timedCall{
				{delay: 1200 * time.Millisecond, err: boom},
				{delay: 2 * time.Second, usage: &llm.Usage{InputTokens: 100, OutputTokens: 10}},
			}}
			m := NewMeter(client, testPricing)

			out, errc := m.Stream(context.Background(), "s", "p")
			require.ErrorIs(t, <-errc, boom)
			m.Mark("review")
			for range out {
			}

			_, err := m.Generate(context.Background(), "s", "p")
			require.NoError(t, err)
			m.Mark("check")

			assert.Equal(t, "time 3.2s: review 1.2s (failed), check 2.0s", m.TimeSummary())
		})
	})

	t.Run("pre-cancelled context still surfaces already-queued provider error", func(t *testing.T) {
		t.Parallel()

		boom := errors.New("provider error")
		for range 50 {
			m := NewMeter(readyErrorStreamLLM{err: boom}, testPricing)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			out, errc := m.Stream(ctx, "s", "p")
			for range out {
			}
			require.ErrorIs(t, <-errc, boom)
		}
	})

	t.Run("cancellation after completed stream does not mark it failed", func(t *testing.T) {
		t.Parallel()

		for range 50 {
			synctest.Test(t, func(t *testing.T) {
				done := make(chan struct{})
				client := &completedStreamLLM{
					delay: time.Second,
					usage: &llm.Usage{InputTokens: 100, OutputTokens: 10},
					done:  done,
				}
				m := NewMeter(client, testPricing)

				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				out, errc := m.Stream(ctx, "s", "p")
				_, ok := <-out
				require.True(t, ok)
				<-done
				cancel()
				for range out {
				}
				require.NoError(t, <-errc)
				m.Mark("review")

				assert.Equal(t, "time 1.0s", m.TimeSummary())
			})
		}
	})

	t.Run("cancellation while forwarding a chunk reports failure even if upstream closed", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			done := make(chan struct{})
			client := &completedStreamLLM{
				delay: time.Second,
				usage: &llm.Usage{InputTokens: 100, OutputTokens: 10},
				done:  done,
			}
			m := NewMeter(client, testPricing)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			out, errc := m.Stream(ctx, "s", "p")
			<-done
			synctest.Wait()
			cancel()
			synctest.Wait()
			for range out {
			}
			require.ErrorIs(t, <-errc, context.Canceled)
			m.Mark("review")

			assert.Equal(t, "time 1.0s (failed)", m.TimeSummary())
			_, calls := m.Total()
			assert.Equal(t, 1, calls)
		})
	})
}

type readyErrorStreamLLM struct {
	err error
}

func (readyErrorStreamLLM) Generate(context.Context, string, string) (llm.Response, error) {
	panic("not called")
}

func (r readyErrorStreamLLM) Stream(context.Context, string, string) (<-chan llm.Response, <-chan error) {
	in := make(chan llm.Response)
	close(in)

	errc := make(chan error, 1)
	errc <- r.err
	close(errc)

	return in, errc
}

type completedStreamLLM struct {
	delay time.Duration
	usage *llm.Usage
	done  chan struct{}
}

func (completedStreamLLM) Generate(context.Context, string, string) (llm.Response, error) {
	panic("not called")
}

func (c *completedStreamLLM) Stream(context.Context, string, string) (<-chan llm.Response, <-chan error) {
	in := make(chan llm.Response, 1)
	errc := make(chan error, 1)

	go func() {
		time.Sleep(c.delay)
		in <- llm.Response{Content: "ok", Usage: c.usage}
		close(errc)
		close(in)
		close(c.done)
	}()

	return in, errc
}

type stalledStreamLLM struct {
	err      error
	errDelay time.Duration
}

func (stalledStreamLLM) Generate(context.Context, string, string) (llm.Response, error) {
	panic("not called")
}

func (s stalledStreamLLM) Stream(ctx context.Context, _, _ string) (<-chan llm.Response, <-chan error) {
	out := make(chan llm.Response)
	errc := make(chan error, 1)
	if s.err != nil {
		go func() {
			select {
			case <-time.After(s.errDelay):
				errc <- s.err
			case <-ctx.Done():
			}
			// Leave out and errc open to simulate a provider stalled in cleanup.
		}()
	}

	return out, errc
}
