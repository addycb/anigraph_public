package reranker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"anigraph/backend/internal/logging"
)

var logger = logging.Component("reranker")

// MinFavoritesForReranker is the gating threshold validated by the cold-start
// study (see docs/RERANKER_OPERATIONS.md). Below this many qualifying signals,
// the reranker regresses against the baseline; the caller should fall back.
const MinFavoritesForReranker = 3

// MinItemsForListReranker is the gating threshold for list-scoped recs. Lists
// are noisier than favorites (a casual watchlist is weaker signal than an
// explicit favorite), so require a higher floor before the reranker is used.
const MinItemsForListReranker = 6

// Config controls service initialization. Empty fields fall back to safe defaults.
type Config struct {
	ModelPath   string
	EaseCSVPath string
	TailPenalty float32       // 0.5 in production
	ReloadEvery time.Duration // mtime check interval; 0 disables
}

// snapshot bundles model + statics so a single atomic load produces a
// consistent pair. Reloads swap the whole snapshot so Rank can never see a
// new model paired with old statics (or vice versa), which matters if a
// retrain changes feature layout (e.g. TagMatrix.NCols).
type snapshot struct {
	model   *Model
	statics *ItemStatics
}

// Service is the in-process reranker. Safe for concurrent reads; reloads atomic.
type Service struct {
	cfg Config

	// Single atomic snapshot pointer so reads are lock-free and consistent.
	snap atomic.Pointer[snapshot]

	// Single-writer guard for reload routines.
	reloadMu sync.Mutex
	pg       *pgxpool.Pool

	modelMTime time.Time
}

// loadSnapshot returns the current snapshot or a zero-value (not nil) one
// so callers can do `snap.model` / `snap.statics` nil checks uniformly.
func (s *Service) loadSnapshot() snapshot {
	if p := s.snap.Load(); p != nil {
		return *p
	}
	return snapshot{}
}

// NewService constructs a Service. It performs the initial loads synchronously
// so the caller knows whether the model is usable on return.
func NewService(ctx context.Context, pg *pgxpool.Pool, cfg Config) (*Service, error) {
	if cfg.ModelPath == "" {
		return nil, errors.New("reranker: ModelPath is required")
	}
	s := &Service{cfg: cfg, pg: pg}
	if err := s.reloadModel(); err != nil {
		return nil, err
	}
	// Statics need anime_id index from cfcache; ReloadStatics is called by the
	// caller (typically from cfcache.OnReload) once embeddings are ready.
	return s, nil
}

// Ready returns true once both the model and item statics are loaded.
func (s *Service) Ready() bool {
	snap := s.loadSnapshot()
	return snap.model != nil && snap.statics != nil
}

// StartPeriodicReload polls the model file mtime and reloads on change.
// Statics reloads are triggered separately via ReloadStatics (e.g. from
// cfcache.OnReload when embeddings are refreshed).
func (s *Service) StartPeriodicReload(ctx context.Context) {
	if s.cfg.ReloadEvery <= 0 {
		return
	}
	go func() {
		t := time.NewTicker(s.cfg.ReloadEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				st, err := os.Stat(s.cfg.ModelPath)
				if err != nil {
					logger.Warn("reranker model stat failed", "error", err)
					continue
				}
				s.reloadMu.Lock()
				prev := s.modelMTime
				s.reloadMu.Unlock()
				if st.ModTime().Equal(prev) {
					continue
				}
				if err := s.reloadModel(); err != nil {
					logger.Warn("reranker model reload failed", "error", err)
				} else {
					logger.Info("reranker model reloaded", "path", s.cfg.ModelPath)
				}
			}
		}
	}()
}

func (s *Service) reloadModel() error {
	st, err := os.Stat(s.cfg.ModelPath)
	if err != nil {
		return err
	}
	m, err := LoadXGBoostJSON(s.cfg.ModelPath, s.cfg.TailPenalty)
	if err != nil {
		return err
	}
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	s.modelMTime = st.ModTime()
	prev := s.loadSnapshot()
	s.snap.Store(&snapshot{model: m, statics: prev.statics})
	return nil
}

// ReloadStatics rebuilds ItemStatics from the database for the given anime IDs.
// Wire this to cfcache.OnReload so the static feature tables refresh whenever
// CF embeddings do.
func (s *Service) ReloadStatics(ctx context.Context, animeIDs []int, idToIdx map[int]int) error {
	pop, err := LoadItemPopularity(ctx, s.pg, idToIdx)
	if err != nil {
		return err
	}
	statics, err := LoadItemStatics(ctx, s.pg, animeIDs, idToIdx, pop, s.cfg.EaseCSVPath)
	if err != nil {
		return err
	}
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	prev := s.loadSnapshot()
	s.snap.Store(&snapshot{model: prev.model, statics: statics})
	logger.Info("reranker statics loaded", "items", len(animeIDs))
	return nil
}

// Statics exposes the current ItemStatics for callers that need it (e.g. for
// resolving anime_id -> idx). Returns nil before the first ReloadStatics.
func (s *Service) Statics() *ItemStatics { return s.loadSnapshot().statics }

// LoadUserTagProfile fetches the user's L2-normalized tag profile as a dense
// vector aligned with TagMatrix.NCols. Returns (nil, top10=nil) when missing.
func (s *Service) LoadUserTagProfile(ctx context.Context, anilistUserID int64) (vec []float32, top10 map[int32]struct{}, err error) {
	return s.loadUserTagProfileFromStatics(ctx, s.loadSnapshot().statics, anilistUserID)
}

func (s *Service) loadUserTagProfileFromStatics(ctx context.Context, statics *ItemStatics, anilistUserID int64) (vec []float32, top10 map[int32]struct{}, err error) {
	if statics == nil || statics.TagMatrix == nil {
		return nil, nil, errors.New("reranker: statics not loaded")
	}
	nTags := statics.TagMatrix.NCols
	row := s.pg.QueryRow(ctx,
		`SELECT tag_vec FROM user_tag_profile WHERE anilist_user_id = $1`,
		anilistUserID)
	var raw []byte
	if err := row.Scan(&raw); err != nil {
		return nil, nil, err
	}
	var parsed map[string]float64
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, nil, err
	}
	vec = make([]float32, nTags)
	type tagWeight struct {
		tag    int32
		weight float32
	}
	all := make([]tagWeight, 0, len(parsed))
	for k, w := range parsed {
		tid, perr := strconv.ParseInt(k, 10, 32)
		if perr != nil {
			continue
		}
		t32 := int32(tid)
		if int(t32) >= nTags {
			continue
		}
		v := float32(w)
		vec[t32] = v
		all = append(all, tagWeight{t32, v})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].weight > all[j].weight })
	top10 = make(map[int32]struct{}, 10)
	for i, tw := range all {
		if i >= 10 {
			break
		}
		top10[tw.tag] = struct{}{}
	}
	return vec, top10, nil
}

// RankInput bundles everything Rank needs from the caller. The caller is
// responsible for deduplicating against already-watched items before passing
// candidates in (cfcache.TopN's `exclude` already handles this).
type RankInput struct {
	AnilistUserID int64
	TrainAnimeIDs []int
	TrainScores   []float32
	Candidates    []Candidate // pre-sorted desc by FoldinDot
}

// ScoredCandidate is a reranker output: anime_id plus the model's score.
type ScoredCandidate struct {
	AnimeID int
	Score   float32
}

// Rank scores candidates with the trained model and returns them sorted desc.
// Returns nil, ErrNotReady when statics or model haven't loaded yet.
var ErrNotReady = errors.New("reranker: model or statics not loaded")

func (s *Service) Rank(ctx context.Context, in RankInput) ([]ScoredCandidate, error) {
	snap := s.loadSnapshot()
	model := snap.model
	statics := snap.statics
	if model == nil || statics == nil {
		return nil, ErrNotReady
	}

	// Translate train anime_ids to ItemStatics row indices; drop unknown ones.
	trainIdxs := make([]int, 0, len(in.TrainAnimeIDs))
	trainScores := make([]float32, 0, len(in.TrainAnimeIDs))
	for i, aid := range in.TrainAnimeIDs {
		idx, ok := statics.IDToIdx[aid]
		if !ok {
			continue
		}
		trainIdxs = append(trainIdxs, idx)
		if i < len(in.TrainScores) {
			trainScores = append(trainScores, in.TrainScores[i])
		}
	}

	tagVec, top10, err := s.loadUserTagProfileFromStatics(ctx, statics, in.AnilistUserID)
	if err != nil {
		// Tag features will be 0; still useful for users without a profile yet.
		tagVec = nil
		top10 = nil
	}

	feats := statics.ComputeFeatures(FeatureInput{
		TrainIdxs:     trainIdxs,
		TrainScores:   trainScores,
		UserTagVec:    tagVec,
		UserTop10Tags: top10,
	}, in.Candidates)

	scores := model.PredictBatch(feats, nil)

	out := make([]ScoredCandidate, len(in.Candidates))
	for i, c := range in.Candidates {
		// Resolve idx back to anime_id via the statics' AnimeIDs slice.
		var aid int
		if c.Idx >= 0 && c.Idx < len(statics.AnimeIDs) {
			aid = statics.AnimeIDs[c.Idx]
		}
		out[i] = ScoredCandidate{AnimeID: aid, Score: scores[i]}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out, nil
}
