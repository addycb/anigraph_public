package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"anigraph/backend/pkg/retry"

	oai "github.com/sashabaranov/go-openai"
)

// Client wraps the OpenAI API for franchise naming.
type Client struct {
	client *oai.Client
	model  string
}

// FranchiseNameResult holds the AI-generated franchise name.
type FranchiseNameResult struct {
	Name       string  `json:"name"`
	Confidence float64 `json:"confidence"`
}

var logger = slog.Default().With("component", "openai")

// NewClient creates an OpenAI client if the API key is available.
func NewClient() *Client {
	key := os.Getenv("OPENAI_API_KEY")
	if key == "" {
		logger.Warn("OPENAI_API_KEY not set; franchise naming will use fallback methods")
		return nil
	}

	model := os.Getenv("OPENAI_MODEL")
	if model == "" {
		model = "gpt-4o-mini"
	}

	return &Client{
		client: oai.NewClient(key),
		model:  model,
	}
}

// Configured reports whether the client has an API key and is usable.
func (c *Client) Configured() bool { return c != nil && c.client != nil }

// GenerateFranchiseName asks OpenAI for the best franchise name given a list of titles.
func (c *Client) GenerateFranchiseName(ctx context.Context, titles []string) (*FranchiseNameResult, error) {
	if c == nil || c.client == nil {
		return nil, fmt.Errorf("OpenAI client not configured")
	}

	prompt := fmt.Sprintf(`Given these anime titles that belong to the same franchise, determine the best franchise name.
The name should be the most recognizable name for this group of anime.

Titles:
%s

Respond ONLY with a JSON object: {"name": "Franchise Name", "confidence": 0.95}
confidence should be between 0 and 1 indicating how confident you are.`, strings.Join(titles, "\n"))

	var result *FranchiseNameResult

	cfg := retry.DefaultConfig(3)
	cfg.Jitter = false
	cfg.LogFunc = func(format string, args ...any) {
		logger.Info(fmt.Sprintf(format, args...))
	}

	err := retry.Do(cfg, func(_ int) error {
		resp, err := c.client.CreateChatCompletion(ctx, oai.ChatCompletionRequest{
			Model: c.model,
			Messages: []oai.ChatCompletionMessage{
				{Role: oai.ChatMessageRoleUser, Content: prompt},
			},
			Temperature: 0.3,
			MaxTokens:   100,
		})
		if err != nil {
			if strings.Contains(err.Error(), "429") || strings.Contains(err.Error(), "rate") {
				return err // retryable
			}
			return retry.Permanent(fmt.Errorf("OpenAI API error: %w", err))
		}

		if len(resp.Choices) == 0 {
			return retry.Permanent(fmt.Errorf("no choices in response"))
		}

		content := strings.TrimSpace(resp.Choices[0].Message.Content)
		// Strip markdown code fences if present.
		content = strings.TrimPrefix(content, "```json")
		content = strings.TrimPrefix(content, "```")
		content = strings.TrimSuffix(content, "```")
		content = strings.TrimSpace(content)

		result = &FranchiseNameResult{}
		if err := json.Unmarshal([]byte(content), result); err != nil {
			logger.Error("failed to parse response", "content", content, "error", err)
			return retry.Permanent(fmt.Errorf("parse response: %w", err))
		}
		return nil
	})

	return result, err
}

// RateLimitDelay is the minimum delay between OpenAI API calls (120ms = 500 req/min).
const RateLimitDelay = 120 * time.Millisecond

// DefaultEmbeddingModel is the embedding model used by Embed when the
// caller passes an empty model. text-embedding-3-large is the highest-
// quality OpenAI embedder; it supports the Dimensions param (Matryoshka)
// for shortened output. NOTE: embeddings are NOT covered by OpenAI's
// free-daily-usage tier (that only applies to chat/completion models), so
// these calls bill at standard rates — cheap, but not free.
const DefaultEmbeddingModel = oai.LargeEmbedding3

// Embed returns one embedding vector per input string, in order. model
// falls back to DefaultEmbeddingModel when empty; dims, when > 0, requests
// shortened (Matryoshka) output via the Dimensions param. Inputs must each
// be within the model's 8191-token limit — callers are responsible for
// truncation. The whole batch is one request (OpenAI allows up to 2048
// inputs), retried on transient 429/rate errors via pkg/retry.
func (c *Client) Embed(ctx context.Context, inputs []string, model string, dims int) ([][]float32, error) {
	if c == nil || c.client == nil {
		return nil, fmt.Errorf("OpenAI client not configured")
	}
	if len(inputs) == 0 {
		return nil, nil
	}

	m := oai.EmbeddingModel(model)
	if model == "" {
		m = DefaultEmbeddingModel
	}

	var vectors [][]float32
	cfg := retry.DefaultConfig(5)
	cfg.LogFunc = func(format string, args ...any) {
		logger.Info(fmt.Sprintf(format, args...))
	}

	err := retry.Do(cfg, func(_ int) error {
		req := oai.EmbeddingRequest{Input: inputs, Model: m}
		if dims > 0 {
			req.Dimensions = dims
		}
		resp, err := c.client.CreateEmbeddings(ctx, req)
		if err != nil {
			if strings.Contains(err.Error(), "429") || strings.Contains(err.Error(), "rate") {
				return err // retryable
			}
			return retry.Permanent(fmt.Errorf("OpenAI embeddings error: %w", err))
		}
		if len(resp.Data) != len(inputs) {
			return retry.Permanent(fmt.Errorf("embeddings: got %d vectors for %d inputs", len(resp.Data), len(inputs)))
		}
		vectors = make([][]float32, len(resp.Data))
		for _, d := range resp.Data {
			if d.Index < 0 || d.Index >= len(vectors) {
				return retry.Permanent(fmt.Errorf("embeddings: out-of-range index %d", d.Index))
			}
			vectors[d.Index] = d.Embedding
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return vectors, nil
}
