package prices

import (
	"context"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/ionut-t/bark/v2/internal/llm"
)

// Meter is an llm.LLM that adds up what the calls made through it cost
// (from each call's provider-reported cost or pricing when non-nil),
// their token and prompt-cache usage, and how long each step took.
type Meter struct {
	llm.LLM
	pricing *Pricing

	mu               sync.Mutex
	calls, marked    int
	costCalls        int
	usedPricing      bool
	total, markedUSD float64
	tokens, markedT  counts
	parts            []part

	timedCalls, markedTimed int
	duration, markedDur     time.Duration
	stepFailed              bool
	timeParts               []timePart
}

type counts struct {
	input      int64
	cacheRead  int64
	cacheWrite int64
}

func (c counts) sub(other counts) counts {
	return counts{
		input:      c.input - other.input,
		cacheRead:  c.cacheRead - other.cacheRead,
		cacheWrite: c.cacheWrite - other.cacheWrite,
	}
}

func (c counts) hasCache() bool {
	return c.cacheRead > 0 || c.cacheWrite > 0
}

// NewMeter wraps client to count its token and prompt-cache usage, and
// what its calls cost at pricing when pricing is non-nil.
func NewMeter(client llm.LLM, pricing *Pricing) *Meter {
	return &Meter{LLM: client, pricing: pricing}
}

// Pricing is the prices the meter counts with; nil for a nil Meter.
func (m *Meter) Pricing() *Pricing {
	if m == nil {
		return nil
	}
	return m.pricing
}

// Generate makes the call and counts its cost.
func (m *Meter) Generate(ctx context.Context, system, prompt string) (llm.Response, error) {
	start := time.Now()
	resp, err := m.LLM.Generate(ctx, system, prompt)
	m.record(resp.Usage, err == nil, err != nil, time.Since(start))
	return resp, err
}

// SharesPrompts reports whether the client it wraps sends a shared prompt
// on its own (see llm.Sharer).
func (m *Meter) SharesPrompts() bool { return llm.SharesPrompts(m.LLM) }

// GenerateShared makes the call and counts its cost.
func (m *Meter) GenerateShared(ctx context.Context, system, shared, prompt string) (llm.Response, error) {
	start := time.Now()
	resp, err := llm.GenerateShared(ctx, m.LLM, system, shared, prompt)
	m.record(resp.Usage, err == nil, err != nil, time.Since(start))
	return resp, err
}

// Stream passes the stream on and counts its cost when it ends, before the
// response channel is closed.
func (m *Meter) Stream(ctx context.Context, system, prompt string) (<-chan llm.Response, <-chan error) {
	start := time.Now()
	in, errs := m.LLM.Stream(ctx, system, prompt)
	out := make(chan llm.Response)
	outErrs := make(chan error, 1)

	go func() {
		defer close(out)
		defer close(outErrs)

		var usage *llm.Usage
		var gotContent bool
		var streamErr error
		defer func() {
			m.record(usage, streamErr == nil && gotContent, streamErr != nil, time.Since(start))
			if streamErr != nil {
				outErrs <- streamErr
			}
		}()

		finishOnCancel := func() {
			for drained := false; errs != nil && !drained; {
				select {
				case err, ok := <-errs:
					if !ok {
						errs = nil
					} else if err != nil && streamErr == nil {
						streamErr = err
					}
				default:
					drained = true
				}
			}

			if in != nil {
				select {
				case r, ok := <-in:
					if !ok {
						in = nil
					} else if r.Usage != nil {
						usage = r.Usage
					}
				default:
				}
			}

			if streamErr == nil && (in != nil || errs != nil) {
				streamErr = ctx.Err()
			}
		}

		for in != nil || errs != nil {
			select {
			case r, ok := <-in:
				if !ok {
					in = nil
					continue
				}
				if r.Content != "" {
					gotContent = true
				}
				if r.Usage != nil {
					usage = r.Usage
				}
				select {
				case out <- r:
				case <-ctx.Done():
					finishOnCancel()
					if streamErr == nil {
						streamErr = ctx.Err()
					}
					return
				}
			case err, ok := <-errs:
				if !ok {
					errs = nil
					continue
				}
				if err != nil && streamErr == nil {
					streamErr = err
				}
			case <-ctx.Done():
				finishOnCancel()
				return
			}
		}
	}()

	return out, outErrs
}

func (m *Meter) record(u *llm.Usage, completed, failed bool, elapsed time.Duration) {
	var cost float64
	var hasCost, usedPricing bool
	if u != nil {
		if u.Cost != nil {
			cost, hasCost = *u.Cost, true
		} else if m.pricing != nil {
			cost, hasCost, usedPricing = m.pricing.Cost(*u), true, true
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.timedCalls++
	m.duration += max(elapsed, 0)
	// A step's failure reflects its final attempt so a retry within the
	// same step (such as check.Run's ErrPromptTooLong fallback) clears an
	// earlier failed attempt when it succeeds.
	m.stepFailed = failed

	if u == nil {
		if completed {
			m.calls++
		}
		return
	}

	m.calls++
	if hasCost {
		m.costCalls++
		m.total += cost
	}
	if usedPricing {
		m.usedPricing = true
	}
	m.tokens.input += u.InputTokens
	m.tokens.cacheRead += u.CachedInputTokens
	m.tokens.cacheWrite += u.CacheWriteTokens
}

// part is the cost and token counts of the calls one step of a command made.
type part struct {
	label  string
	usd    float64
	tokens counts
}

type timePart struct {
	label    string
	duration time.Duration
	failed   bool
}

// Mark names the calls made since the last Mark (e.g. "review", "check")
// for Summary, CacheSummary, and TimeSummary. Without calls since, it does
// nothing. A nil Meter does nothing.
func (m *Meter) Mark(label string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.calls > m.marked {
		m.parts = append(m.parts, part{
			label:  label,
			usd:    m.total - m.markedUSD,
			tokens: m.tokens.sub(m.markedT),
		})
		m.marked, m.markedUSD, m.markedT = m.calls, m.total, m.tokens
	}

	if m.timedCalls > m.markedTimed {
		m.timeParts = append(m.timeParts, timePart{
			label:    label,
			duration: m.duration - m.markedDur,
			failed:   m.stepFailed,
		})
		m.markedTimed, m.markedDur, m.stepFailed = m.timedCalls, m.duration, false
	}
}

// Total returns the cost of every call so far, and how many there were. A
// nil Meter, or one where any call lacked a cost, returns zero.
func (m *Meter) Total() (usd float64, calls int) {
	if m == nil {
		return 0, 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calls == 0 || m.costCalls != m.calls {
		return 0, 0
	}
	return m.total, m.calls
}

// Summary describes what the calls cost, with each marked step's part when
// there is more than one, and the prices' date when a prices file was used:
//
//	cost $0.0234: review $0.0123, check $0.0111 (prices from 2026-11-09)
//
// It is empty without calls, when any call lacks a cost, or for a nil Meter.
func (m *Meter) Summary() string {
	c := m.Cost()
	if c == nil {
		return ""
	}
	s := "cost " + FormatUSD(c.USD)
	if len(c.Steps) > 1 {
		items := make([]string, len(c.Steps))
		for i, p := range c.Steps {
			items[i] = p.Name + " " + FormatUSD(p.USD)
		}
		s += ": " + strings.Join(items, ", ")
	}
	if c.PricesDate != "" {
		s += " (prices from " + c.PricesDate + ")"
	}
	return s
}

// CacheSummary describes how many input tokens each marked step read from
// or wrote to the provider's prompt cache, omitting steps with no cache
// activity:
//
//	cache: review wrote 12,000; check read 12,000 of 14,000 input tokens
//
// It is empty when no call used the cache, or for a nil Meter.
func (m *Meter) CacheSummary() string {
	if m == nil {
		return ""
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.calls == 0 || !m.tokens.hasCache() {
		return ""
	}

	hasOther := m.calls > m.marked
	stepCount := len(m.parts)
	if hasOther {
		stepCount++
	}
	named := stepCount > 1

	var items []string
	add := func(p part) {
		if !p.tokens.hasCache() {
			return
		}
		item := formatStepCache(p.tokens)
		if named {
			item = p.label + " " + item
		}
		items = append(items, item)
	}
	for _, p := range m.parts {
		add(p)
	}
	if hasOther {
		add(part{label: "other", tokens: m.tokens.sub(m.markedT)})
	}

	return "cache: " + strings.Join(items, "; ") + " input tokens"
}

// TimeSummary describes how long the model calls took, with each marked
// step's duration when more than one measurable step ran:
//
//	time 14.2s: review 8.5s, check 4.2s, verdict rewrite 1.5s
//
// Steps whose duration rounds to zero are omitted; if none are measurable,
// or for a nil Meter, it returns "".
func (m *Meter) TimeSummary() string {
	if m == nil {
		return ""
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.timedCalls == 0 {
		return ""
	}

	all := make([]timePart, len(m.timeParts), len(m.timeParts)+1)
	copy(all, m.timeParts)
	if m.timedCalls > m.markedTimed {
		all = append(all, timePart{
			label:    "other",
			duration: m.duration - m.markedDur,
			failed:   m.stepFailed,
		})
	}

	var measurable []timePart
	var total time.Duration
	for _, p := range all {
		if d := RoundDuration(p.duration); d > 0 {
			measurable = append(measurable, p)
			total += d
		}
	}
	if len(measurable) == 0 {
		return ""
	}

	s := "time " + FormatDuration(RoundDuration(total))
	if len(measurable) == 1 {
		if measurable[0].failed {
			s += " (failed)"
		}
		return s
	}

	items := make([]string, len(measurable))
	for i, p := range measurable {
		item := p.label + " " + FormatDuration(RoundDuration(p.duration))
		if p.failed {
			item += " (failed)"
		}
		items[i] = item
	}

	return s + ": " + strings.Join(items, ", ")
}

func formatStepCache(c counts) string {
	var parts []string
	if c.cacheRead > 0 {
		r := "read " + FormatTokens(c.cacheRead)
		if c.input > 0 {
			r += " of " + FormatTokens(c.input)
		}
		parts = append(parts, r)
	}
	if c.cacheWrite > 0 {
		parts = append(parts, "wrote "+FormatTokens(c.cacheWrite))
	}

	return strings.Join(parts, ", ")
}

// Cost is what a command's model calls cost, as `bark review --format json`
// reports it.
type Cost struct {
	// USD is the cost of every call, in US dollars.
	USD   float64 `json:"usd"`
	Calls int     `json:"calls"`
	// Steps are the parts of USD each step of the command cost, in order:
	// "review", "check", "verdict rewrite", and "other" for calls no step
	// was marked for.
	Steps []Step `json:"steps"`
	// PricesDate is the date of the prices the cost was counted with, when
	// counted from a prices file.
	PricesDate string `json:"pricesDate,omitempty"`
}

// Step is what one step of a command cost.
type Step struct {
	Name string  `json:"name"`
	USD  float64 `json:"usd"`
}

// Cost returns what the calls cost so far, with each marked step's part
// (see Mark), rounded to a millionth of a dollar. It is nil without calls,
// when any call lacked a cost, or for a nil Meter.
func (m *Meter) Cost() *Cost {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calls == 0 || m.costCalls != m.calls {
		return nil
	}
	steps := make([]Step, 0, len(m.parts)+1)
	for _, p := range m.parts {
		steps = append(steps, Step{Name: p.label, USD: roundUSD(p.usd)})
	}
	if m.calls > m.marked {
		steps = append(steps, Step{Name: "other", USD: roundUSD(m.total - m.markedUSD)})
	}
	var pricesDate string
	if m.usedPricing && m.pricing != nil {
		pricesDate = m.pricing.Date
	}
	return &Cost{USD: roundUSD(m.total), Calls: m.calls, Steps: steps, PricesDate: pricesDate}
}

// roundUSD rounds usd to a millionth of a dollar, so sums of float prices
// don't show as 0.30000000000000004.
func roundUSD(usd float64) float64 {
	return math.Round(usd*1e6) / 1e6
}
