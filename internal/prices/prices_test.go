package prices

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var today = time.Date(2026, 11, 9, 15, 0, 0, 0, time.UTC)

func sample(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "models.dev.json"))
	require.NoError(t, err)
	return data
}

func TestParseKeepsBarkProvidersPrices(t *testing.T) {
	t.Parallel()

	f, err := Parse(sample(t), SourceURL, today)
	require.NoError(t, err)

	assert.Equal(t, SourceURL, f.Source)
	assert.Equal(t, "2026-11-09", f.Date)
	assert.ElementsMatch(t, []string{"google", "google-vertex", "anthropic", "openai", "openrouter"}, keys(f.Providers))
	assert.Equal(t, 8, f.Models())

	google := f.Providers["google"]
	assert.NotContains(t, google, "gemini-embedding", "a model without prices is left out")
	assert.Equal(t, Price{Input: 0.75, Output: 3.75, Reasoning: 3.75, CacheRead: 0.075, CacheWrite: 0.75}, google["gemini-3.6-flash"])
	assert.Equal(t, Price{
		Input: 2, Output: 12, Reasoning: 12, CacheRead: 0.2, CacheWrite: 2,
		Tiers: []Tier{{Over: 200_000, Input: 4, Output: 18, Reasoning: 18, CacheRead: 0.4, CacheWrite: 4}},
	}, google["gemini-3.1-pro-preview"])
	assert.Equal(t, []Tier{{Over: 200_000, Input: 2.5, Output: 15, Reasoning: 15, CacheRead: 2.5, CacheWrite: 2.5}}, google["gemini-old-pro"].Tiers,
		"context_over_200k is used when there are no tiers")
	assert.Equal(t, []Tier{{Over: 272_000, Input: 10, Output: 45, Reasoning: 45, CacheRead: 1, CacheWrite: 10}}, f.Providers["openai"]["gpt-5.5"].Tiers,
		"tiers win over context_over_200k")
}

func TestParseFailsWithoutBarkProviders(t *testing.T) {
	t.Parallel()

	_, err := Parse([]byte(`{"mistral":{"models":{"m":{"cost":{"input":1,"output":2}}}}}`), "x", today)
	require.ErrorContains(t, err, "no prices for Bark's providers in x")

	_, err = Parse([]byte(`<html>`), "x", today)
	require.Error(t, err)
}

func TestFetch(t *testing.T) {
	t.Parallel()

	data := sample(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api.json" {
			http.Error(w, "gone", http.StatusNotFound)
			return
		}
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	f, err := Fetch(context.Background(), srv.Client(), srv.URL+"/api.json", today)
	require.NoError(t, err)
	assert.Equal(t, 8, f.Models())

	_, err = Fetch(context.Background(), srv.Client(), srv.URL+"/missing.json", today)
	require.ErrorContains(t, err, "404")
}

func TestSaveAndLoad(t *testing.T) {
	t.Parallel()

	f, err := Parse(sample(t), SourceURL, today)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "nested", FileName)
	require.NoError(t, Save(path, f))

	got, gotPath, err := Load(filepath.Join(t.TempDir(), "none.json"), path)
	require.NoError(t, err)
	assert.Equal(t, path, gotPath)
	assert.Equal(t, f, *got)

	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary file is left behind")
}

func TestLoadWithoutFiles(t *testing.T) {
	t.Parallel()

	f, path, err := Load(filepath.Join(t.TempDir(), "none.json"))
	require.NoError(t, err)
	assert.Nil(t, f)
	assert.Empty(t, path)
}

func TestCost(t *testing.T) {
	t.Parallel()

	// Every price is set, as Parse saves them.
	flash := Price{Input: 0.75, Output: 3.75, Reasoning: 3.75, CacheRead: 0.075, CacheWrite: 0.75}
	pro := Price{
		Input: 2, Output: 12, Reasoning: 12, CacheRead: 0.2, CacheWrite: 2,
		Tiers: []Tier{{Over: 200_000, Input: 4, Output: 18, Reasoning: 18, CacheRead: 0.4, CacheWrite: 4}},
	}
	haiku := Price{
		Input: 0.1, Output: 0.5, Reasoning: 0.5, CacheRead: 0.01, CacheWrite: 0.125,
		Tiers: []Tier{{Over: 100_000, Input: 0.5, Output: 2.5, Reasoning: 2.5, CacheRead: 0.05, CacheWrite: 0.625}},
	}

	tests := []struct {
		name  string
		price Price
		usage llm.Usage
		want  float64
	}{
		{
			name:  "thinking outside the output at the reasoning price",
			price: flash,
			usage: llm.Usage{InputTokens: 10_000, OutputTokens: 1_000, TotalTokens: 13_000},
			want:  (10_000*0.75 + 1_000*3.75 + 2_000*3.75) / 1e6,
		},
		{
			name:  "cached input at the cache price",
			price: flash,
			usage: llm.Usage{InputTokens: 10_000, CachedInputTokens: 4_000, OutputTokens: 100, TotalTokens: 10_100},
			want:  (6_000*0.75 + 4_000*0.075 + 100*3.75) / 1e6,
		},
		{
			name:  "a prompt at the tier's size keeps the base prices",
			price: pro,
			usage: llm.Usage{InputTokens: 200_000, OutputTokens: 1_000, TotalTokens: 201_000},
			want:  (200_000*2 + 1_000*12) / 1e6,
		},
		{
			name:  "a prompt over the tier's size pays the tier's prices for all of it",
			price: pro,
			usage: llm.Usage{InputTokens: 200_001, OutputTokens: 1_000, TotalTokens: 201_001},
			want:  (200_001*4 + 1_000*18) / 1e6,
		},
		{
			name:  "cached tokens count towards the tier",
			price: haiku,
			usage: llm.Usage{InputTokens: 120_000, CachedInputTokens: 90_000, CacheWriteTokens: 10_000, OutputTokens: 500, TotalTokens: 120_500},
			want:  (20_000*0.5 + 90_000*0.05 + 10_000*0.625 + 500*2.5) / 1e6,
		},
		{
			name:  "a reasoning price different from the output price",
			price: Price{Rates: Rates{Input: 1, Output: 2, Reasoning: 3}},
			usage: llm.Usage{InputTokens: 100, OutputTokens: 10, TotalTokens: 1_110},
			want:  (100*1 + 10*2 + 1_000*3) / 1e6,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.InDelta(t, tt.want, tt.price.Cost(tt.usage), 1e-12)
		})
	}
}

func TestCostPicksTheHighestTierPassed(t *testing.T) {
	t.Parallel()

	// Unordered on purpose: the highest size the prompt is over wins.
	p := Price{Input: 1, Output: 1, Tiers: []Tier{
		{Over: 128_000, Input: 3, Output: 3},
		{Over: 32_000, Input: 2, Output: 2},
	}}
	assert.InDelta(t, 10_000*1/1e6, p.Cost(llm.Usage{InputTokens: 10_000, TotalTokens: 10_000}), 1e-12)
	assert.InDelta(t, 50_000*2/1e6, p.Cost(llm.Usage{InputTokens: 50_000, TotalTokens: 50_000}), 1e-12)
	assert.InDelta(t, 150_000*3/1e6, p.Cost(llm.Usage{InputTokens: 150_000, TotalTokens: 150_000}), 1e-12)
}

func TestFormatUSD(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "$0.0000", FormatUSD(0))
	assert.Equal(t, "$0.0123", FormatUSD(0.01234))
	assert.Equal(t, "$0.9999", FormatUSD(0.99991))
	assert.Equal(t, "$1.50", FormatUSD(1.5))
}

// For reads relative paths, so these tests change the working directory
// and can't run in parallel.
func TestForPrefersTheRepoFile(t *testing.T) {
	repo, storage := t.TempDir(), t.TempDir()
	t.Chdir(repo)

	writePrices(t, filepath.Join(storage, FileName), "2026-10-01", 1)
	writePrices(t, RepoPath, "2026-11-09", 2)

	p, err := For(storage, "gemini", "gemini-3.6-flash")
	require.NoError(t, err)
	require.NotNil(t, p)
	assert.Equal(t, "2026-11-09", p.Date)
	assert.Equal(t, RepoPath, p.Path)
	assert.InDelta(t, 2.0, p.Price.Input, 0)

	require.NoError(t, os.Remove(RepoPath))
	p, err = For(storage, "gemini", "models/gemini-3.6-flash")
	require.NoError(t, err)
	require.NotNil(t, p)
	assert.Equal(t, "2026-10-01", p.Date)
	assert.Equal(t, filepath.Join(storage, FileName), p.Path)
}

func TestForProvidersAndMissingPrices(t *testing.T) {
	storage := t.TempDir()
	t.Chdir(t.TempDir())

	p, err := For(storage, "gemini", "gemini-3.6-flash")
	require.NoError(t, err, "no prices file is not an error")
	assert.Nil(t, p)

	writePrices(t, filepath.Join(storage, FileName), "2026-11-09", 1)

	p, err = For(storage, "ollama", "gemma3:12b")
	require.NoError(t, err, "Ollama has no prices")
	assert.Nil(t, p)

	p, err = For(storage, "vertexai", "gemini-3.6-flash")
	require.NoError(t, err)
	assert.NotNil(t, p, "Vertex AI reads google-vertex")

	_, err = For(storage, "gemini", "gemini-9")
	require.ErrorIs(t, err, ErrNotListed)
	assert.ErrorContains(t, err, "gemini model gemini-9")

	require.NoError(t, os.WriteFile(filepath.Join(storage, FileName), []byte("{"), 0o644))
	_, err = For(storage, "gemini", "gemini-3.6-flash")
	require.ErrorContains(t, err, "reading prices from")
}

func writePrices(t *testing.T, path, date string, input float64) {
	t.Helper()
	price := Price{Input: input, Output: 1}
	require.NoError(t, Save(path, File{Source: SourceURL, Date: date, Providers: map[string]map[string]Price{
		"google":        {"gemini-3.6-flash": price},
		"google-vertex": {"gemini-3.6-flash": price},
	}}))
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// A price models.dev doesn't list is filled in when the prices are saved,
// so the saved file lists every price and the cost needs no defaults.
func TestParseFillsInMissingPrices(t *testing.T) {
	t.Parallel()

	f, err := Parse(sample(t), SourceURL, today)
	require.NoError(t, err)

	assert.Equal(t, Price{Input: 0.75, Output: 3.75, Reasoning: 3.75, CacheRead: 0.075, CacheWrite: 0.75},
		f.Providers["google"]["gemini-3.6-flash"],
		"thinking at the output price, cache writes at the input price")
	assert.Equal(t, []Tier{{Over: 200_000, Input: 4, Output: 18, Reasoning: 18, CacheRead: 0.4, CacheWrite: 4}},
		f.Providers["google"]["gemini-3.1-pro-preview"].Tiers,
		"a tier's missing prices come from its own input and output prices")
}

func TestParseTierTakesTheBasePricesItLeavesOut(t *testing.T) {
	t.Parallel()

	f, err := Parse([]byte(`{"anthropic":{"models":{"m":{"cost":{
		"input": 1, "output": 2, "reasoning": 5, "cache_read": 0.1,
		"tiers": [{"input": 3, "output": 4, "tier": {"type": "context", "size": 10}}]
	}}}}}`), "x", today)
	require.NoError(t, err)
	assert.Equal(t, []Tier{{Over: 10, Input: 3, Output: 4, Reasoning: 5, CacheRead: 0.1, CacheWrite: 3}},
		f.Providers["anthropic"]["m"].Tiers)
}

// Zero is a price, not a missing one: free cache reads stay free.
func TestZeroPriceIsFree(t *testing.T) {
	t.Parallel()

	f, err := Parse([]byte(`{"openai":{"models":{"m":{"cost":{
		"input": 1, "output": 2, "cache_read": 0,
		"tiers": [{"input": 3, "output": 4, "cache_read": 0, "tier": {"type": "context", "size": 1000}}]
	}}}}}`), "x", today)
	require.NoError(t, err)
	p := f.Providers["openai"]["m"]

	short := llm.Usage{InputTokens: 1_000, CachedInputTokens: 600, OutputTokens: 10, TotalTokens: 1_010}
	assert.InDelta(t, (400*1+10*2)/1e6, p.Cost(short), 1e-12)
	long := llm.Usage{InputTokens: 2_000, CachedInputTokens: 600, OutputTokens: 10, TotalTokens: 2_010}
	assert.InDelta(t, (1_400*3+10*4)/1e6, p.Cost(long), 1e-12, "a tier's zero is kept too")

	// And a saved zero is read back as zero.
	path := filepath.Join(t.TempDir(), FileName)
	require.NoError(t, Save(path, f))
	got, _, err := Load(path)
	require.NoError(t, err)
	assert.InDelta(t, p.Cost(long), got.Providers["openai"]["m"].Cost(long), 1e-12)
}

// Tier sizes are int64; sorting them must not depend on int's size (the
// difference of these two doesn't fit a 32-bit int).
func TestParseSortsTiersOfAnySize(t *testing.T) {
	t.Parallel()

	f, err := Parse([]byte(`{"google":{"models":{"m":{"cost":{"input": 1, "output": 1, "tiers": [
		{"input": 3, "output": 3, "tier": {"type": "context", "size": 3000000000}},
		{"input": 2, "output": 2, "tier": {"type": "context", "size": 100000}}
	]}}}}}`), "x", today)
	require.NoError(t, err)
	tiers := f.Providers["google"]["m"].Tiers
	require.Len(t, tiers, 2)
	assert.Equal(t, []int64{100_000, 3_000_000_000}, []int64{tiers[0].Over, tiers[1].Over})
}

// Models that can't review code (embeddings, speech, images, music) are
// left out: models.dev gives them a type, or output other than text.
func TestParseLeavesOutModelsThatDontWriteText(t *testing.T) {
	t.Parallel()

	f, err := Parse(sample(t), SourceURL, today)
	require.NoError(t, err)

	for _, name := range []string{"gemini-embedding-2", "gemini-3.1-flash-tts-preview", "lyria-3-pro-preview"} {
		assert.NotContains(t, f.Providers["google"], name)
	}
	assert.NotContains(t, f.Providers["openai"], "gpt-image-2")
	assert.Contains(t, f.Providers["google"], "gemini-3.6-flash", "a model listing its text output is kept")
	assert.Contains(t, f.Providers["google"], "gemini-3.1-pro-preview", "a model without modalities is kept")
	assert.Equal(t, 8, f.Models())
}

func TestFormatTokens(t *testing.T) {
	t.Parallel()

	tests := []struct {
		n    int64
		want string
	}{
		{n: 0, want: "0"},
		{n: 500, want: "500"},
		{n: 1_000, want: "1,000"},
		{n: 12_345, want: "12,345"},
		{n: 1_234_567, want: "1,234,567"},
		{n: -100, want: "-100"},
		{n: -1_000, want: "-1,000"},
	}

	for _, tc := range tests {
		assert.Equal(t, tc.want, FormatTokens(tc.n))
	}
}

func TestRoundDuration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   time.Duration
		want time.Duration
	}{
		{in: -5 * time.Second, want: 0},
		{in: 0, want: 0},
		{in: 4 * time.Millisecond, want: 0},
		{in: 5 * time.Millisecond, want: 10 * time.Millisecond},
		{in: 423 * time.Millisecond, want: 420 * time.Millisecond},
		{in: 995 * time.Millisecond, want: time.Second},
		{in: 4234 * time.Millisecond, want: 4200 * time.Millisecond},
		{in: 59_950 * time.Millisecond, want: time.Minute},
		{in: time.Minute + 5600*time.Millisecond, want: time.Minute + 6*time.Second},
	}

	for _, tc := range tests {
		assert.Equal(t, tc.want, RoundDuration(tc.in))
	}
}

func TestFormatDuration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   time.Duration
		want string
	}{
		{in: 50 * time.Millisecond, want: "50ms"},
		{in: 4200 * time.Millisecond, want: "4.2s"},
		{in: 59_940 * time.Millisecond, want: "59.9s"},
		{in: 59_950 * time.Millisecond, want: "1m 0s"},
		{in: 59_990 * time.Millisecond, want: "1m 0s"},
		{in: 3*time.Minute + 5*time.Second, want: "3m 5s"},
	}

	for _, tc := range tests {
		assert.Equal(t, tc.want, FormatDuration(tc.in))
	}
}

// OpenRouter reports what each call cost, so For has no prices for it even
// when the file lists the model; ListPrice does, for a dry run.
func TestListPriceOpenRouter(t *testing.T) {
	storage := t.TempDir()
	t.Chdir(t.TempDir())

	p, err := ListPrice(storage, "openrouter", "qwen/qwen3-coder")
	require.NoError(t, err, "no prices file is not an error")
	assert.Nil(t, p)

	save := func(path string, providers map[string]map[string]Price) {
		t.Helper()
		require.NoError(t, Save(path, File{Date: "2026-12-21", Providers: providers}))
	}
	cached := filepath.Join(storage, FileName)
	save(cached, map[string]map[string]Price{
		"openrouter": {
			"qwen/qwen3-coder":  {Input: 0.3, Output: 1},
			"z-ai/glm-5.3:free": {},
		},
	})

	p, err = ListPrice(storage, "openrouter", "qwen/qwen3-coder")
	require.NoError(t, err)
	require.NotNil(t, p)
	assert.InDelta(t, 0.3, p.Price.Input, 0)
	assert.True(t, p.Routed)

	p, err = ListPrice(storage, "openrouter", "z-ai/glm-5.3:free")
	require.NoError(t, err)
	assert.NotNil(t, p, "a listed variant has its own price")

	for _, model := range []string{"qwen/qwen3-coder:nitro", "qwen/qwen3-coder:floor", "z-ai/glm-5.3", "openrouter/auto", "models/qwen/qwen3-coder"} {
		_, err = ListPrice(storage, "openrouter", model)
		require.ErrorIs(t, err, ErrNotListed, model)
		assert.ErrorContains(t, err, model)
	}

	for _, model := range []string{"qwen/qwen3-coder", "not/listed"} {
		p, err = For(storage, "openrouter", model)
		require.NoError(t, err, "a real call must not warn about prices")
		assert.Nil(t, p)
	}

	// Files saved before Bark kept OpenRouter's prices have none.
	old := map[string]map[string]Price{"google": {"gemini-3.6-flash": {Input: 1}}}
	save(cached, old)
	_, err = ListPrice(storage, "openrouter", "qwen/qwen3-coder")
	require.ErrorIs(t, err, ErrNotListed)
	assert.ErrorContains(t, err, "run bark prices to update it")

	save(RepoPath, old)
	_, err = ListPrice(storage, "openrouter", "qwen/qwen3-coder")
	assert.ErrorContains(t, err, "run bark prices --repo to update it")
}
