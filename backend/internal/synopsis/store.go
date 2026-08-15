package synopsis

import (
	"context"
	"errors"
	"fmt"

	"anigraph/backend/internal/gradient"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Get returns the cached synopsis for an anime, or (zero, false, nil) if
// no row exists.
func Get(ctx context.Context, pool *pgxpool.Pool, animeID int) (Synopsis, bool, error) {
	var s Synopsis
	err := pool.QueryRow(ctx, `
		SELECT hook, card, page FROM anime_synopsis WHERE anime_id = $1
	`, animeID).Scan(&s.Hook, &s.Card, &s.Page)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Synopsis{}, false, nil
		}
		return Synopsis{}, false, err
	}
	return s, true, nil
}

// Upsert writes a synopsis to anime_synopsis, overwriting any existing row.
func Upsert(ctx context.Context, pool *pgxpool.Pool, animeID int, s Synopsis, model string, usedReviews bool) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO anime_synopsis (anime_id, hook, card, page, used_reviews, model, generated_at)
		VALUES ($1, $2, $3, $4, $5, $6, NOW())
		ON CONFLICT (anime_id) DO UPDATE SET
			hook = EXCLUDED.hook,
			card = EXCLUDED.card,
			page = EXCLUDED.page,
			used_reviews = EXCLUDED.used_reviews,
			model = EXCLUDED.model,
			generated_at = NOW()
	`, animeID, s.Hook, s.Card, s.Page, usedReviews, model)
	return err
}

// Ensure returns a usable synopsis for an anime, generating + persisting
// one on the fly if the cache is empty. Returns ErrNoFacts if the anime
// has no description or genres to work from.
func Ensure(ctx context.Context, pool *pgxpool.Pool, gc *gradient.Client, animeID int) (Synopsis, error) {
	if got, ok, err := Get(ctx, pool, animeID); err != nil {
		return Synopsis{}, err
	} else if ok {
		return got, nil
	}
	res, err := Generate(ctx, pool, gc, animeID, Options{})
	if err != nil {
		return Synopsis{}, err
	}
	if err := Upsert(ctx, pool, animeID, res.Synopsis, DefaultModel, res.UsedReviews); err != nil {
		return Synopsis{}, fmt.Errorf("upsert: %w", err)
	}
	return res.Synopsis, nil
}
