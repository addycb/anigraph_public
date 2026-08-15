package reranker

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// FeatureNames lists the 17 features in the exact order the trained model expects.
// Must stay in lockstep with pipeline/recsys/build_ltr_dataset_reviewnlp.py (base + NLP extras).
var FeatureNames = [...]string{
	"foldin_cf_dot",
	"foldin_cf_rank_inv",
	"ease_agg_score",
	"tag_cosine",
	"tag_jaccard_top10",
	"studio_overlap",
	"staff_weighted_overlap",
	"log_interaction_count",
	"mean_score",
	"year_gap",
	"user_list_size_log",
	"user_mean_score",
	"user_score_std",
	"user_tag_entropy",
	"franchise_match",
	"desc_cosine",
	"axis_cosine",
}

const NumFeatures = len(FeatureNames)

// CSR is a compact compressed-sparse-row matrix used for tag, staff and EASE tables.
// Indptr has length NRows+1; row i spans Indices[Indptr[i]:Indptr[i+1]] / Data[...].
type CSR struct {
	NRows, NCols int
	Indptr       []int32
	Indices      []int32
	Data         []float32
}

// Row returns the (indices, values) pair for a single row.
func (m *CSR) Row(i int) (indices []int32, values []float32) {
	if i < 0 || i >= m.NRows {
		return nil, nil
	}
	lo, hi := m.Indptr[i], m.Indptr[i+1]
	return m.Indices[lo:hi], m.Data[lo:hi]
}

// SumRows accumulates rows[rowIdxs[*]] into dst (length NCols). dst is zeroed first.
func (m *CSR) SumRows(rowIdxs []int, dst []float32) {
	for i := range dst {
		dst[i] = 0
	}
	for _, r := range rowIdxs {
		if r < 0 || r >= m.NRows {
			continue
		}
		lo, hi := m.Indptr[r], m.Indptr[r+1]
		for k := lo; k < hi; k++ {
			dst[m.Indices[k]] += m.Data[k]
		}
	}
}

// DotRow returns sum_j m.Row(i)[j] * vec[j].
func (m *CSR) DotRow(i int, vec []float32) float32 {
	if i < 0 || i >= m.NRows {
		return 0
	}
	lo, hi := m.Indptr[i], m.Indptr[i+1]
	var s float32
	for k := lo; k < hi; k++ {
		s += m.Data[k] * vec[m.Indices[k]]
	}
	return s
}

// ItemStatics is the in-memory copy of all per-item feature inputs.
// Aligned with AnimeIDs[]; row i in every per-item array describes anime AnimeIDs[i].
type ItemStatics struct {
	AnimeIDs []int
	IDToIdx  map[int]int

	Pop         []int64
	MeanScore   []float32 // global-mean-imputed
	Year        []float32 // NaN for missing
	FranchiseID []int64   // -1 for NULL

	Top10Tags   []map[int32]struct{}
	TagMatrix   *CSR // (n_items, n_tags) L2-normalized
	StudioSets  []map[int32]struct{}
	StaffMatrix *CSR // (n_items, n_staff) L1-normalized per row
	EaseB       *CSR // (n_items, n_items) item-item EASE

	DescMatrix *CSR   // (n_items, desc_vocab) L2-normalized per row
	DescHas    []bool // whether the item has a description_vector.vector row
	AxisMatrix *CSR   // (n_items, axis_vocab) L2-normalized per row
	AxisHas    []bool // whether the item has a description_vector.axis_vector row
}

// LoadItemStatics builds an ItemStatics for the given embedding-aligned anime IDs.
// idToIdx must map anime_id -> row index identical to the order of animeIDs.
// easeCSVPath may be empty; in that case ease_agg_score will be 0.
func LoadItemStatics(
	ctx context.Context,
	pg *pgxpool.Pool,
	animeIDs []int,
	idToIdx map[int]int,
	pop []int64,
	easeCSVPath string,
) (*ItemStatics, error) {
	n := len(animeIDs)
	out := &ItemStatics{
		AnimeIDs:    animeIDs,
		IDToIdx:     idToIdx,
		Pop:         pop,
		MeanScore:   make([]float32, n),
		Year:        make([]float32, n),
		FranchiseID: make([]int64, n),
		Top10Tags:   make([]map[int32]struct{}, n),
		StudioSets:  make([]map[int32]struct{}, n),
	}
	for i := range out.Year {
		out.Year[i] = float32(math.NaN())
	}
	for i := range out.FranchiseID {
		out.FranchiseID[i] = -1
	}

	if err := loadAnimeMetadata(ctx, pg, animeIDs, idToIdx, out); err != nil {
		return nil, fmt.Errorf("load anime metadata: %w", err)
	}
	tagMatrix, top10, err := loadTags(ctx, pg, animeIDs, idToIdx)
	if err != nil {
		return nil, fmt.Errorf("load tags: %w", err)
	}
	out.TagMatrix = tagMatrix
	out.Top10Tags = top10

	if err := loadStudios(ctx, pg, animeIDs, idToIdx, out); err != nil {
		return nil, fmt.Errorf("load studios: %w", err)
	}
	staffMatrix, err := loadStaff(ctx, pg, animeIDs, idToIdx)
	if err != nil {
		return nil, fmt.Errorf("load staff: %w", err)
	}
	out.StaffMatrix = staffMatrix

	easeB, err := loadEaseCSV(easeCSVPath, n, idToIdx)
	if err != nil {
		return nil, fmt.Errorf("load ease csv: %w", err)
	}
	out.EaseB = easeB

	descMat, descHas, err := loadDescriptionVectors(ctx, pg, animeIDs, idToIdx, "vector")
	if err != nil {
		return nil, fmt.Errorf("load description_vector.vector: %w", err)
	}
	out.DescMatrix = descMat
	out.DescHas = descHas

	axisMat, axisHas, err := loadDescriptionVectors(ctx, pg, animeIDs, idToIdx, "axis_vector")
	if err != nil {
		return nil, fmt.Errorf("load description_vector.axis_vector: %w", err)
	}
	out.AxisMatrix = axisMat
	out.AxisHas = axisHas

	return out, nil
}

// loadDescriptionVectors loads a JSONB dict column from description_vector into an
// L2-row-normalized CSR. Vocab keys are interned into a local term->col map
// (unlike tags, the keys here are free-form strings). Returns (matrix, hasVec).
func loadDescriptionVectors(
	ctx context.Context, pg *pgxpool.Pool,
	animeIDs []int, idToIdx map[int]int, column string,
) (*CSR, []bool, error) {
	n := len(animeIDs)
	hasVec := make([]bool, n)

	q := fmt.Sprintf(
		`SELECT anime_id, %s FROM description_vector WHERE %s IS NOT NULL AND anime_id = ANY($1)`,
		column, column,
	)
	rows, err := pg.Query(ctx, q, animeIDs)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	termToCol := make(map[string]int32)
	var entries []csrEntry

	for rows.Next() {
		var aid int
		var raw []byte
		if err := rows.Scan(&aid, &raw); err != nil {
			return nil, nil, err
		}
		idx, ok := idToIdx[aid]
		if !ok {
			continue
		}
		var vec map[string]float64
		if err := json.Unmarshal(raw, &vec); err != nil {
			return nil, nil, fmt.Errorf("description_vector.%s parse anime %d: %w", column, aid, err)
		}
		any := false
		for term, w := range vec {
			if !isFiniteNonzero(w) {
				continue
			}
			col, ok := termToCol[term]
			if !ok {
				col = int32(len(termToCol))
				termToCol[term] = col
			}
			entries = append(entries, csrEntry{int32(idx), col, float32(w)})
			any = true
		}
		if any {
			hasVec[idx] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	mat := buildCSR(n, len(termToCol), entries)
	// L2-normalize each row (matches Python _load_jsonb_vectors).
	for r := 0; r < mat.NRows; r++ {
		lo, hi := mat.Indptr[r], mat.Indptr[r+1]
		var sq float32
		for k := lo; k < hi; k++ {
			sq += mat.Data[k] * mat.Data[k]
		}
		if sq == 0 {
			continue
		}
		inv := float32(1.0 / math.Sqrt(float64(sq)))
		for k := lo; k < hi; k++ {
			mat.Data[k] *= inv
		}
	}
	return mat, hasVec, nil
}

func isFiniteNonzero(v float64) bool {
	return v != 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

func loadAnimeMetadata(
	ctx context.Context, pg *pgxpool.Pool,
	animeIDs []int, idToIdx map[int]int, out *ItemStatics,
) error {
	rows, err := pg.Query(ctx,
		`SELECT id, season_year, mean_score, franchise_id
		   FROM anime WHERE id = ANY($1)`, animeIDs)
	if err != nil {
		return err
	}
	defer rows.Close()

	raw := make([]float32, len(animeIDs))
	for i := range raw {
		raw[i] = float32(math.NaN())
	}
	for rows.Next() {
		var id int
		var year *int
		var meanScore *float64
		var franchiseID *int64
		if err := rows.Scan(&id, &year, &meanScore, &franchiseID); err != nil {
			return err
		}
		idx, ok := idToIdx[id]
		if !ok {
			continue
		}
		if year != nil {
			out.Year[idx] = float32(*year)
		}
		if meanScore != nil {
			raw[idx] = float32(*meanScore)
		}
		if franchiseID != nil {
			out.FranchiseID[idx] = *franchiseID
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	// Global-mean impute (matches Python).
	var sum float64
	var count int
	for _, v := range raw {
		if !math.IsNaN(float64(v)) {
			sum += float64(v)
			count++
		}
	}
	globalMean := float32(70.0)
	if count > 0 {
		globalMean = float32(sum / float64(count))
	}
	for i, v := range raw {
		if math.IsNaN(float64(v)) {
			out.MeanScore[i] = globalMean
		} else {
			out.MeanScore[i] = v
		}
	}
	return nil
}

func loadTags(
	ctx context.Context, pg *pgxpool.Pool,
	animeIDs []int, idToIdx map[int]int,
) (*CSR, []map[int32]struct{}, error) {
	n := len(animeIDs)

	// Top-10 tags by rank (anime_tag table)
	type rankedTag struct {
		rank int
		tag  int32
	}
	rankedByItem := make(map[int][]rankedTag)
	rows, err := pg.Query(ctx,
		`SELECT anime_id, tag_id, rank FROM anime_tag
		   WHERE anime_id = ANY($1) AND rank IS NOT NULL`, animeIDs)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var aid int
		var tid, rk int
		if err := rows.Scan(&aid, &tid, &rk); err != nil {
			rows.Close()
			return nil, nil, err
		}
		rankedByItem[aid] = append(rankedByItem[aid], rankedTag{rk, int32(tid)})
	}
	rows.Close()

	top10 := make([]map[int32]struct{}, n)
	for i := range top10 {
		top10[i] = map[int32]struct{}{}
	}
	for aid, lst := range rankedByItem {
		idx, ok := idToIdx[aid]
		if !ok {
			continue
		}
		sort.Slice(lst, func(i, j int) bool { return lst[i].rank > lst[j].rank })
		take := 10
		if len(lst) < take {
			take = len(lst)
		}
		for _, rt := range lst[:take] {
			top10[idx][rt.tag] = struct{}{}
		}
	}

	// anime_tag_vector — JSONB {tag_id: weight}, already L2-normalized in pipeline.
	var entries []csrEntry
	var maxTagID int32

	rows, err = pg.Query(ctx,
		`SELECT anime_id, tag_vec FROM anime_tag_vector WHERE anime_id = ANY($1)`,
		animeIDs)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var aid int
		var raw []byte
		if err := rows.Scan(&aid, &raw); err != nil {
			return nil, nil, err
		}
		idx, ok := idToIdx[aid]
		if !ok {
			continue
		}
		var vec map[string]float64
		if err := json.Unmarshal(raw, &vec); err != nil {
			return nil, nil, fmt.Errorf("anime_tag_vector parse for anime %d: %w", aid, err)
		}
		for tidStr, w := range vec {
			tid64, err := strconv.ParseInt(tidStr, 10, 32)
			if err != nil {
				continue
			}
			tid := int32(tid64)
			if tid > maxTagID {
				maxTagID = tid
			}
			entries = append(entries, csrEntry{int32(idx), tid, float32(w)})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	mat := buildCSR(n, int(maxTagID)+1, entries)
	return mat, top10, nil
}

func loadStudios(
	ctx context.Context, pg *pgxpool.Pool,
	animeIDs []int, idToIdx map[int]int, out *ItemStatics,
) error {
	for i := range out.StudioSets {
		out.StudioSets[i] = map[int32]struct{}{}
	}
	rows, err := pg.Query(ctx,
		`SELECT anime_id, studio_id FROM anime_studio WHERE anime_id = ANY($1)`,
		animeIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var aid, sid int
		if err := rows.Scan(&aid, &sid); err != nil {
			return err
		}
		idx, ok := idToIdx[aid]
		if !ok {
			continue
		}
		out.StudioSets[idx][int32(sid)] = struct{}{}
	}
	return rows.Err()
}

func loadStaff(
	ctx context.Context, pg *pgxpool.Pool,
	animeIDs []int, idToIdx map[int]int,
) (*CSR, error) {
	var entries []csrEntry
	var maxStaffID int32

	rows, err := pg.Query(ctx,
		`SELECT anime_id, staff_id, COALESCE(weight, 1.0)::float4 FROM anime_staff
		   WHERE anime_id = ANY($1)`, animeIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var aid int
		var sid int
		var w float32
		if err := rows.Scan(&aid, &sid, &w); err != nil {
			return nil, err
		}
		idx, ok := idToIdx[aid]
		if !ok {
			continue
		}
		sid32 := int32(sid)
		if sid32 > maxStaffID {
			maxStaffID = sid32
		}
		entries = append(entries, csrEntry{int32(idx), sid32, w})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	mat := buildCSR(len(animeIDs), int(maxStaffID)+1, entries)
	// L1-normalize each row so staff_weighted_overlap is bounded ~[0,1] (matches Python).
	for r := 0; r < mat.NRows; r++ {
		lo, hi := mat.Indptr[r], mat.Indptr[r+1]
		var s float32
		for k := lo; k < hi; k++ {
			s += mat.Data[k]
		}
		if s == 0 {
			continue
		}
		inv := 1.0 / s
		for k := lo; k < hi; k++ {
			mat.Data[k] *= inv
		}
	}
	return mat, nil
}

// loadEaseCSV parses the EASE neighbor CSV into a (n_items, n_items) sparse matrix.
// Format: header line, then rows of `anime_id,recommended_anime_id,score,...`.
func loadEaseCSV(path string, n int, idToIdx map[int]int) (*CSR, error) {
	if path == "" {
		return &CSR{NRows: n, NCols: n, Indptr: make([]int32, n+1)}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &CSR{NRows: n, NCols: n, Indptr: make([]int32, n+1)}, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var entries []csrEntry

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	first := true
	for scanner.Scan() {
		line := scanner.Text()
		if first {
			first = false
			continue
		}
		parts := strings.SplitN(line, ",", 4)
		if len(parts) < 3 {
			continue
		}
		srcID, err := strconv.Atoi(parts[0])
		if err != nil {
			continue
		}
		dstID, err := strconv.Atoi(parts[1])
		if err != nil {
			continue
		}
		score, err := strconv.ParseFloat(parts[2], 32)
		if err != nil {
			continue
		}
		srcIdx, ok := idToIdx[srcID]
		if !ok {
			continue
		}
		dstIdx, ok := idToIdx[dstID]
		if !ok {
			continue
		}
		entries = append(entries, csrEntry{int32(srcIdx), int32(dstIdx), float32(score)})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return buildCSR(n, n, entries), nil
}

type csrEntry struct {
	row, col int32
	val      float32
}

// buildCSR converts a flat list of (row, col, value) entries into a CSR matrix.
// Entries with duplicate (row, col) are summed (matches scipy.sparse default).
func buildCSR(nRows, nCols int, entries []csrEntry) *CSR {
	indptr := make([]int32, nRows+1)
	for _, e := range entries {
		indptr[e.row+1]++
	}
	for i := 1; i <= nRows; i++ {
		indptr[i] += indptr[i-1]
	}

	indices := make([]int32, len(entries))
	data := make([]float32, len(entries))
	cursor := append([]int32(nil), indptr[:nRows]...)
	for _, e := range entries {
		k := cursor[e.row]
		indices[k] = e.col
		data[k] = e.val
		cursor[e.row]++
	}
	return &CSR{
		NRows:   nRows,
		NCols:   nCols,
		Indptr:  indptr,
		Indices: indices,
		Data:    data,
	}
}

// FeatureInput captures the per-user inputs needed to compute reranker features.
type FeatureInput struct {
	TrainIdxs     []int              // indices into ItemStatics rows
	TrainScores   []float32          // raw 60-100 scores (synthesized for unscored favorites)
	UserTagVec    []float32          // dense, length = ItemStatics.TagMatrix.NCols
	UserTop10Tags map[int32]struct{} // user's top-10 tag IDs by weight
}

// Candidate is one item to score, already paired with its fold-in dot product.
// Pass candidates pre-sorted descending by FoldinDot — that order determines
// the rank-inverse feature, matching cfcache.TopN's output.
type Candidate struct {
	Idx       int
	FoldinDot float32
}

// ComputeFeatures returns an [n_candidates][NumFeatures]float32 matrix.
// Order mirrors `candidates` exactly. The 15 features and their order match
// pipeline/recsys/build_ltr_dataset.py:compute_features_for_user.
func (s *ItemStatics) ComputeFeatures(in FeatureInput, candidates []Candidate) [][]float32 {
	feats := make([][]float32, len(candidates))
	for i := range feats {
		feats[i] = make([]float32, NumFeatures)
	}

	// EASE aggregate: easeAgg[i] = sum over train rows of EaseB[train, i].
	var easeAgg []float32
	if s.EaseB != nil && len(s.EaseB.Data) > 0 {
		easeAgg = make([]float32, s.EaseB.NCols)
		s.EaseB.SumRows(in.TrainIdxs, easeAgg)
	}

	// Studios: union over train items.
	trainStudios := make(map[int32]struct{})
	for _, t := range in.TrainIdxs {
		if t < 0 || t >= len(s.StudioSets) {
			continue
		}
		for sid := range s.StudioSets[t] {
			trainStudios[sid] = struct{}{}
		}
	}

	// Staff vector: sum of staff rows over train, L1-normalized.
	var userStaff []float32
	if s.StaffMatrix != nil && s.StaffMatrix.NCols > 0 {
		userStaff = make([]float32, s.StaffMatrix.NCols)
		s.StaffMatrix.SumRows(in.TrainIdxs, userStaff)
		var sum float32
		for _, v := range userStaff {
			sum += v
		}
		if sum > 0 {
			inv := 1.0 / sum
			for i := range userStaff {
				userStaff[i] *= inv
			}
		}
	}

	// Median of train years (NaN-skipped).
	trainYears := make([]float32, 0, len(in.TrainIdxs))
	for _, t := range in.TrainIdxs {
		if t < 0 || t >= len(s.Year) {
			continue
		}
		y := s.Year[t]
		if !math.IsNaN(float64(y)) {
			trainYears = append(trainYears, y)
		}
	}
	medianYear := float32(2010.0)
	if n := len(trainYears); n > 0 {
		sort.Slice(trainYears, func(i, j int) bool { return trainYears[i] < trainYears[j] })
		if n%2 == 1 {
			medianYear = trainYears[n/2]
		} else {
			medianYear = (trainYears[n/2-1] + trainYears[n/2]) / 2
		}
	}

	// Description / axis fold-in user vectors: score-weighted mean over train items
	// with coverage, then L2-normalized. Matches build_ltr_dataset_reviewnlp.py:foldin_cosine.
	userDescVec := buildFoldinUserVec(s.DescMatrix, s.DescHas, in.TrainIdxs, in.TrainScores)
	userAxisVec := buildFoldinUserVec(s.AxisMatrix, s.AxisHas, in.TrainIdxs, in.TrainScores)

	// Train franchises.
	trainFranchises := make(map[int64]struct{})
	for _, t := range in.TrainIdxs {
		if t < 0 || t >= len(s.FranchiseID) {
			continue
		}
		if f := s.FranchiseID[t]; f >= 0 {
			trainFranchises[f] = struct{}{}
		}
	}

	// User scalars (broadcast across all candidates).
	userListSizeLog := float32(math.Log1p(float64(len(in.TrainIdxs))))
	var userMeanScore, userScoreStd float32
	if n := len(in.TrainScores); n > 0 {
		var sum float32
		for _, v := range in.TrainScores {
			sum += v
		}
		userMeanScore = sum / float32(n)
		if n > 1 {
			var sq float32
			for _, v := range in.TrainScores {
				d := v - userMeanScore
				sq += d * d
			}
			// numpy.std default uses ddof=0 (population std).
			userScoreStd = float32(math.Sqrt(float64(sq / float32(n))))
		}
	}
	userTagEntropy := tagEntropy(in.UserTagVec)

	for i, c := range candidates {
		idx := c.Idx
		f := feats[i]

		f[0] = c.FoldinDot
		f[1] = 1.0 / (1.0 + float32(i))
		if easeAgg != nil && idx >= 0 && idx < len(easeAgg) {
			f[2] = easeAgg[idx]
		}
		if len(in.UserTagVec) > 0 && s.TagMatrix != nil {
			f[3] = s.TagMatrix.DotRow(idx, in.UserTagVec)
		}
		if len(in.UserTop10Tags) > 0 && idx >= 0 && idx < len(s.Top10Tags) {
			inter := 0
			for tid := range s.Top10Tags[idx] {
				if _, ok := in.UserTop10Tags[tid]; ok {
					inter++
				}
			}
			f[4] = float32(inter) / 10.0
		}
		if idx >= 0 && idx < len(s.StudioSets) {
			cs := s.StudioSets[idx]
			if n := len(cs); n > 0 {
				inter := 0
				for sid := range cs {
					if _, ok := trainStudios[sid]; ok {
						inter++
					}
				}
				f[5] = float32(inter) / float32(n)
			}
		}
		if userStaff != nil && s.StaffMatrix != nil {
			f[6] = s.StaffMatrix.DotRow(idx, userStaff)
		}
		if idx >= 0 && idx < len(s.Pop) {
			f[7] = float32(math.Log1p(float64(s.Pop[idx])))
		}
		if idx >= 0 && idx < len(s.MeanScore) {
			f[8] = s.MeanScore[idx]
		}
		if idx >= 0 && idx < len(s.Year) {
			cy := s.Year[idx]
			if math.IsNaN(float64(cy)) {
				f[9] = 10.0
			} else {
				d := cy - medianYear
				if d < 0 {
					d = -d
				}
				f[9] = d
			}
		} else {
			f[9] = 10.0
		}
		f[10] = userListSizeLog
		f[11] = userMeanScore
		f[12] = userScoreStd
		f[13] = userTagEntropy
		if idx >= 0 && idx < len(s.FranchiseID) {
			if fid := s.FranchiseID[idx]; fid >= 0 {
				if _, ok := trainFranchises[fid]; ok {
					f[14] = 1.0
				}
			}
		}
		if userDescVec != nil && s.DescMatrix != nil && idx >= 0 && idx < len(s.DescHas) && s.DescHas[idx] {
			f[15] = s.DescMatrix.DotRow(idx, userDescVec)
		}
		if userAxisVec != nil && s.AxisMatrix != nil && idx >= 0 && idx < len(s.AxisHas) && s.AxisHas[idx] {
			f[16] = s.AxisMatrix.DotRow(idx, userAxisVec)
		}
	}
	return feats
}

// buildFoldinUserVec builds an L2-normalized user vector: the score-weighted mean of
// rows from mat for train items with coverage. Returns nil if no coverage or zero norm
// (callers should treat nil as "emit 0 for every candidate").
func buildFoldinUserVec(
	mat *CSR, hasVec []bool,
	trainIdxs []int, trainScores []float32,
) []float32 {
	if mat == nil || mat.NCols == 0 || len(hasVec) == 0 {
		return nil
	}
	var totalW float32
	for i, t := range trainIdxs {
		if t < 0 || t >= len(hasVec) || !hasVec[t] {
			continue
		}
		w := trainScores[i]
		if w > 0 {
			totalW += w
		}
	}
	if totalW <= 0 {
		return nil
	}
	dst := make([]float32, mat.NCols)
	invTotal := 1.0 / totalW
	for i, t := range trainIdxs {
		if t < 0 || t >= len(hasVec) || !hasVec[t] {
			continue
		}
		w := trainScores[i]
		if w <= 0 {
			continue
		}
		scale := w * invTotal
		lo, hi := mat.Indptr[t], mat.Indptr[t+1]
		for k := lo; k < hi; k++ {
			dst[mat.Indices[k]] += mat.Data[k] * scale
		}
	}
	var sq float32
	for _, v := range dst {
		sq += v * v
	}
	if sq == 0 {
		return nil
	}
	inv := float32(1.0 / math.Sqrt(float64(sq)))
	for i := range dst {
		dst[i] *= inv
	}
	return dst
}

// tagEntropy is the Shannon entropy of |vec| treated as a probability mass after
// L1-normalization. Matches build_ltr_dataset.py:tag_entropy on sparse vectors
// (zeros contribute nothing in either implementation).
func tagEntropy(vec []float32) float32 {
	var total float64
	for _, v := range vec {
		if v < 0 {
			v = -v
		}
		total += float64(v)
	}
	if total <= 0 {
		return 0
	}
	inv := 1.0 / total
	var s float64
	for _, v := range vec {
		if v < 0 {
			v = -v
		}
		if v == 0 {
			continue
		}
		p := float64(v) * inv
		s -= p * math.Log(p+1e-12)
	}
	return float32(s)
}

// LoadItemPopularity counts qualifying interactions per CF item from the live DB.
// Matches the fallback path in pipeline/recsys/eval_reranker.py:load_item_popularity.
func LoadItemPopularity(
	ctx context.Context, pg *pgxpool.Pool,
	idToIdx map[int]int,
) ([]int64, error) {
	pop := make([]int64, len(idToIdx))
	rows, err := pg.Query(ctx, `
		SELECT ci.anime_id, COUNT(*)::bigint
		  FROM anilist_user_media aum
		  JOIN cf_item_index ci ON ci.anilist_media_id = aum.anilist_media_id
		 WHERE aum.media_type = 'ANIME' AND NOT aum.private
		   AND ci.anime_id IS NOT NULL
		 GROUP BY ci.anime_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var aid int
		var cnt int64
		if err := rows.Scan(&aid, &cnt); err != nil {
			return nil, err
		}
		if idx, ok := idToIdx[aid]; ok {
			pop[idx] = cnt
		}
	}
	return pop, rows.Err()
}
