package reviewsummary

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"anigraph/backend/internal/gradient"

	"github.com/jackc/pgx/v5/pgxpool"
	oai "github.com/sashabaranov/go-openai"
)

type reviewRow struct {
	summary string
	body    string
	score   int
}

func callAndParse(ctx context.Context, gc *gradient.Client, model, systemPrompt, userMsg string, lg *slog.Logger) (Summary, error) {
	resp, err := gc.Chat(ctx, gradient.ChatRequest{
		Model: model,
		Messages: []oai.ChatCompletionMessage{
			{Role: oai.ChatMessageRoleSystem, Content: systemPrompt},
			{Role: oai.ChatMessageRoleUser, Content: userMsg},
		},
		Temperature: 0.3,
		MaxTokens:   1800,
		JSONMode:    true,
		Logger:      lg,
	})
	if err != nil {
		return Summary{}, fmt.Errorf("gradient: %w", err)
	}
	if len(resp.Choices) == 0 {
		return Summary{}, errors.New("gradient returned no choices")
	}
	return parseSummaryJSON(resp.Choices[0].Message.Content)
}

func parseSummaryJSON(s string) (Summary, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start < 0 || end <= start {
		return Summary{}, errors.New("no JSON object")
	}
	var sum Summary
	if err := json.Unmarshal([]byte(s[start:end+1]), &sum); err != nil {
		return Summary{}, err
	}
	return sum, nil
}

// groundComparedTo drops any "Title — reason" entries whose Title isn't
// substring-present in the source review text. Conservative defense
// against fabricated comparisons.
func groundComparedTo(input []string, sourceText string) []string {
	if len(input) == 0 {
		return input
	}
	low := strings.ToLower(sourceText)
	out := make([]string, 0, len(input))
	for _, entry := range input {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		title := titleFromComparedTo(entry)
		if title == "" {
			continue
		}
		if strings.Contains(low, strings.ToLower(title)) {
			out = append(out, entry)
		}
	}
	return out
}

func titleFromComparedTo(entry string) string {
	for _, sep := range []string{" — ", " – ", " - ", ": "} {
		if i := strings.Index(entry, sep); i > 0 {
			return strings.TrimSpace(entry[:i])
		}
	}
	return strings.TrimSpace(entry)
}

func stripBulletMarkers(in []string) []string {
	if len(in) == 0 {
		return in
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		for {
			trimmed := strings.TrimPrefix(s, "* ")
			if trimmed == s {
				trimmed = strings.TrimPrefix(s, "- ")
			}
			if trimmed == s {
				trimmed = strings.TrimPrefix(s, "• ")
			}
			if trimmed == s {
				break
			}
			s = strings.TrimSpace(trimmed)
		}
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// fetchDiverseReviews samples reviews across the score distribution
// (NTILE-by-score, longest K per quartile) so the summary sees more
// than just superfan essays and articulate haters.
func fetchDiverseReviews(ctx context.Context, pool *pgxpool.Pool, animeID, perQuartile int) ([]reviewRow, error) {
	rows, err := pool.Query(ctx, `
		WITH eligible AS (
			SELECT COALESCE(summary, '') AS summary,
			       COALESCE(review_text, '') AS body,
			       COALESCE(score, 0) AS score
			FROM anime_review
			WHERE anime_id = $1
			  AND COALESCE(review_text, '') <> ''
			  AND LENGTH(COALESCE(review_text, '')) >= 200
		),
		bucketed AS (
			SELECT *, NTILE(4) OVER (ORDER BY score) AS quartile
			FROM eligible
		),
		ranked AS (
			SELECT *, ROW_NUMBER() OVER (PARTITION BY quartile ORDER BY LENGTH(body) DESC) AS rn
			FROM bucketed
		)
		SELECT summary, body, score
		FROM ranked
		WHERE rn <= $2
		ORDER BY quartile, rn
	`, animeID, perQuartile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []reviewRow{}
	for rows.Next() {
		var r reviewRow
		if err := rows.Scan(&r.summary, &r.body, &r.score); err != nil {
			return nil, err
		}
		body := cleanReview(r.body)
		if len(body) < 80 {
			continue
		}
		r.body = body
		out = append(out, r)
	}
	return out, nil
}

func buildPrompt(reviews []reviewRow) string {
	var b strings.Builder
	b.WriteString("REVIEWS:\n\n")
	for i, r := range reviews {
		fmt.Fprintf(&b, "Review %d (score %d/100):\n", i+1, r.score)
		if r.summary != "" {
			fmt.Fprintf(&b, "Summary: %s\n", r.summary)
		}
		b.WriteString(truncateForPrompt(r.body, 1800))
		b.WriteString("\n\n")
	}
	return b.String()
}

// htmlTagRE matches any HTML tag, including the empty "<>" that the old
// hand-rolled scanner also stripped (hence * rather than +).
var htmlTagRE = regexp.MustCompile(`<[^>]*>`)

func cleanReview(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "<br>", "\n")
	s = strings.ReplaceAll(s, "<br/>", "\n")
	s = strings.ReplaceAll(s, "<br />", "\n")
	s = htmlTagRE.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = strings.ReplaceAll(s, "&quot;", `"`)
	s = strings.ReplaceAll(s, "&#39;", "'")
	s = strings.Join(strings.Fields(s), " ")
	return s
}

func truncateForPrompt(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && s[cut] != ' ' {
		cut--
	}
	if cut < max/2 {
		cut = max
	}
	return strings.TrimSpace(s[:cut]) + " […truncated]"
}
