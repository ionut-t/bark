package vertexai

import (
	"context"

	"github.com/ionut-t/bark/v2/internal/llm/genai"
	g "google.golang.org/genai"
)

// New leaves the HTTP client to genai. Its Vertex AI client comes from
// Google's auth library, whose transport already sends HTTP/2 pings after
// 31s of quiet and sets up client certificates; a client of our own would
// lose that setup.
func New(ctx context.Context, model, project, location, effort string) (*genai.GenAI, error) {
	return genai.New(ctx, model, effort, g.ClientConfig{
		Backend:  g.BackendVertexAI,
		Project:  project,
		Location: location,
	})
}
