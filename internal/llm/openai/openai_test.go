package openai

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/llm/llmtest"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStream_StreamErrorAndCloseErrorDoNotHang(t *testing.T) {
	o := &OpenAI{
		model: "gpt-test",
		client: openai.NewClient(
			option.WithAPIKey("test"),
			option.WithBaseURL("http://llm.test"),
			option.WithHTTPClient(llmtest.StreamErrorClient()),
			option.WithMaxRetries(0),
		),
	}

	out, errc := o.Stream(t.Context(), "", "prompt")
	llmtest.AssertStreamCloses(t, out, errc)
}

func TestNew(t *testing.T) {
	c := New("some-model", "fake-key", "high")
	require.NotNil(t, c)
	assert.Equal(t, "some-model", c.model)
	assert.Equal(t, "high", c.effort)
}

// The check sends the review's prompt as a message of its own, ending where
// the review's prompt ended, so OpenAI finds the review's cache entry
// there; instructions come after the input on GPT-6.2 and later.
func TestSharedParams_SendSharedAsItsOwnMessage(t *testing.T) {
	o := New("gpt-test", "fake-key", "")
	body, err := json.Marshal(o.sharedParams("system", "review prompt", "check prompt"))
	require.NoError(t, err)

	var got struct {
		Instructions string `json:"instructions"`
		Input        []struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"input"`
		PromptCacheOptions json.RawMessage `json:"prompt_cache_options"`
	}
	require.NoError(t, json.Unmarshal(body, &got))
	assert.Equal(t, "system", got.Instructions)
	require.Len(t, got.Input, 2)
	for i, want := range []string{"review prompt", "check prompt"} {
		assert.Equal(t, "user", got.Input[i].Role)
		require.Len(t, got.Input[i].Content, 1)
		assert.Equal(t, "input_text", got.Input[i].Content[0].Type)
		assert.Equal(t, want, got.Input[i].Content[0].Text)
	}
	assert.Nil(t, got.PromptCacheOptions, "older models may not take cache options: the implicit default finds the entry")
}

// The review's prompt is one user message, the same as the first message of
// a call that shares it, so the two inputs match up to its end.
func TestParams_PromptIsTheSharedFirstMessage(t *testing.T) {
	o := New("gpt-test", "fake-key", "")
	single, err := json.Marshal(o.params("review system", "review prompt").Input)
	require.NoError(t, err)
	shared, err := json.Marshal(o.sharedParams("check system", "review prompt", "check prompt").Input.OfInputItemList[:1])
	require.NoError(t, err)
	assert.JSONEq(t, string(shared), string(single))
}

// Only models that put the instructions after the input (GPT-6.2 and later)
// can read a shared prompt from another call's cache; on others the check
// would only grow. A name Bark can't read the version of doesn't share.
func TestSharesPrompts(t *testing.T) {
	for model, want := range map[string]bool{
		"gpt-6.2-sol":             true,
		"gpt-6.2":                 true,
		"gpt-6.3-astra":           true,
		"gpt-6.10-sol":            true,
		"gpt-7":                   true,
		"gpt-7.0-mini":            true,
		"gpt-6.1-sol":             false,
		"gpt-6-sol":               false,
		"gpt-5.5":                 false,
		"gpt-4o":                  false,
		"o3":                      false,
		"ft:gpt-6.2-sol:org::abc": false,
		"gpt-6.2x":                false,
		"":                        false,
	} {
		assert.Equal(t, want, llm.SharesPrompts(New(model, "fake-key", "")), model)
	}
}

// OpenAI's error for a prompt over the context window is told apart, so
// the check can fall back to its shorter layout.
func TestGenerateShared_PromptTooLong(t *testing.T) {
	o := &OpenAI{
		model: "gpt-6.2-sol",
		client: openai.NewClient(
			option.WithAPIKey("test"),
			option.WithBaseURL("http://llm.test"),
			option.WithHTTPClient(llmtest.ErrorClient(http.StatusBadRequest,
				`{"error":{"message":"too long","type":"invalid_request_error","param":"input","code":"context_length_exceeded"}}`)),
			option.WithMaxRetries(0),
		),
	}
	_, err := o.GenerateShared(t.Context(), "system", "shared", "prompt")
	assert.ErrorIs(t, err, llm.ErrPromptTooLong)

	o.client = openai.NewClient(
		option.WithAPIKey("test"),
		option.WithBaseURL("http://llm.test"),
		option.WithHTTPClient(llmtest.ErrorClient(http.StatusBadRequest,
			`{"error":{"message":"bad","type":"invalid_request_error","param":"model","code":"model_not_found"}}`)),
		option.WithMaxRetries(0),
	)
	_, err = o.GenerateShared(t.Context(), "system", "shared", "prompt")
	require.Error(t, err)
	assert.NotErrorIs(t, err, llm.ErrPromptTooLong)
}
