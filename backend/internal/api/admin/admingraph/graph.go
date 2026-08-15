package admingraph

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	gosync "sync"
	"sync/atomic"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"anigraph/backend/internal/api/admin/shared"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/graphpayload"
	"anigraph/backend/internal/logging"
)

var logger = logging.Component("admin_graph")

func newOpLogger(ctx context.Context, operation string) (*slog.Logger, string) {
	runID := logging.NewRunID()
	attrs := []any{"operation", operation, "run_id", runID}
	if requestID := logging.RequestID(ctx); requestID != "" {
		attrs = append(attrs, "request_id", requestID)
	}
	return logger.With(attrs...), runID
}

// Handler holds dependencies for graph admin endpoints.
type Handler struct {
	*shared.Deps
}

// NewHandler creates a graph admin Handler.
func NewHandler(deps *shared.Deps) *Handler {
	return &Handler{Deps: deps}
}

// Staff role categorization — mirrors vue-app/src/utils/staffCategories.ts
var roleToCategoryMap = buildRoleCategoryMap()

var categoryToGroup = map[string]string{
	"series_direction":      "direction",
	"episode_direction":     "direction",
	"writing":               "writing_story",
	"character_design":      "design",
	"visual_design":         "design",
	"music":                 "music_op_ed",
	"opening_ending":        "music_op_ed",
	"animation_supervision": "animation",
	"key_animation":         "animation",
	"inbetween_animation":   "animation",
	"color_design":          "art_color",
	"art_direction":         "art_color",
	"photography":           "post_production",
	"cg":                    "post_production",
	"editing":               "post_production",
	"sound_production":      "sound",
	"production":            "production_group",
	"other":                 "other",
}

func buildRoleCategoryMap() map[string]string {
	m := map[string]string{}
	cats := map[string][]string{
		"series_direction":      {"Director", "監督", "Chief Director", "総監督", "Series Director", "シリーズディレクター", "Assistant Director", "副監督", "助監督", "Series Episode Director", "シリーズ演出", "Chief Episode Director", "チーフ演出"},
		"episode_direction":     {"Episode Director", "演出", "Storyboard", "絵コンテ", "Unit Director", "ユニットディレクター", "Assistant Episode Director", "演出補", "Storyboard Assistant", "絵コンテ補"},
		"writing":               {"Original Work", "原作", "Original Story", "原案", "Series Composition", "シリーズ構成", "Script", "脚本", "Screenplay", "Scenario", "シナリオ", "Story", "ストーリー"},
		"character_design":      {"Character Design", "キャラクターデザイン", "Original Character Design", "Costume Design", "コスチュームデザイン", "Character Designer", "キャラデザ", "Assistant Character Designer", "キャラクターデザイン協力", "キャラクターデザイン補佐", "Sub-Character Design", "サブキャラクターデザイン"},
		"visual_design":         {"Prop Design", "プロップデザイン", "Mechanical Design", "メカニックデザイン", "メカデザイン", "Mecha Design", "Creature Design", "クリーチャーデザイン", "Monster Design", "モンスターデザイン", "Conceptual Design", "コンセプトデザイン", "World Design", "世界観設定", "Title Logo Design", "タイトルロゴデザイン", "ロゴデザイン", "Typography Design", "フォントデザイン", "フォント協力"},
		"music":                 {"Music", "音楽", "Composer", "作曲", "Music Composition", "音楽制作", "Theme Song", "主題歌", "Opening Theme", "OP", "Ending Theme", "ED", "Lyricist", "作詞", "Arranger", "編曲"},
		"opening_ending":        {"OP Director", "OP演出", "OP Storyboard", "OP絵コンテ", "OP Animation", "OP作画", "ED Director", "ED演出", "ED Storyboard", "ED絵コンテ", "ED Animation", "ED作画", "Opening Animation Director", "OP作画監督", "Ending Animation Director", "ED作画監督"},
		"animation_supervision": {"Chief Animation Director", "総作画監督", "総作監", "Animation Director", "作画監督", "作監", "Assistant Animation Director", "作画監督補佐", "Action Animation Director", "アクション作画監督", "アクション作監", "Mechanical Animation Director", "メカ作画監督", "メカ作監", "Mecha Animation Director", "Effects Animation Director", "エフェクト作画監督", "エフェクト作監", "Layout Animation Director", "レイアウト作画監督", "Chief Chief Animation Director", "総総作画監督"},
		"key_animation":         {"Key Animation", "原画", "一原", "Key Animator", "キーアニメーター", "2nd Key Animation", "第二原画", "Layout", "レイアウト", "Genga"},
		"inbetween_animation":   {"In-Between Animation", "動画", "In-Between Check", "動画検査", "Douga"},
		"color_design":          {"Color Design", "色彩設計", "色彩設定", "Color Designer", "Color Coordination", "色指定", "Color Coordinator", "Finishing", "仕上", "仕上げ", "Paint", "ペイント", "Digital Paint", "デジタルペイント", "Digital Coloring", "デジタル彩色", "Finishing Check", "仕上検査", "仕上げ検査"},
		"art_direction":         {"Art Director", "美術監督", "Art Designer", "美術デザイン", "Background Art", "背景", "Art Design", "美術設定", "Setting", "設定", "Art Setting"},
		"photography":           {"Director of Photography", "撮影監督", "Photography", "撮影", "Composite", "合成", "Compositing", "Special Effects", "特殊効果", "2D Works", "2Dワークス", "2Dデザイン", "Monitor Graphics", "モニターグラフィックス"},
		"cg":                    {"3DCG Director", "3DCG監督", "3DCG", "3D Animation", "3Dアニメーション", "CG Modeling", "CGモデリング", "3D Modeling", "3Dモデリング", "CG Animation", "CGアニメーション", "Rigging", "リギング"},
		"editing":               {"Editing", "編集", "Editor", "Developing", "現像"},
		"sound_production":      {"Sound Director", "音響監督", "Sound Production", "音響制作", "Sound Production Manager", "音響制作担当", "Sound Effects", "効果", "Recording", "録音", "Recording Studio", "録音スタジオ", "Audio Director", "音響ディレクター"},
		"production":            {"Producer", "プロデューサー", "Executive Producer", "エグゼクティブプロデューサー", "Line Producer", "ラインプロデューサー", "Production", "製作", "Production Producer", "制作プロデューサー", "Production Desk", "制作デスク", "Production Manager", "制作担当", "制作マネージャー", "Production Assistant", "制作進行", "Design Production", "設定制作", "Design Manager", "設定マネージャー", "Design Control", "設定管理", "General Planning", "総合企画", "Planning", "企画", "Animation Production", "制作", "Production Cooperation", "制作協力", "Animation Production Cooperation", "アニメーション制作協力", "Production Committee / Copyright", "製作・著作"},
	}
	for cat, roles := range cats {
		for _, role := range roles {
			m[role] = cat
		}
	}
	return m
}

// extractAllRoles extracts all role strings from a Neo4j role value (string or []any).
func extractAllRoles(v any) []string {
	switch val := v.(type) {
	case string:
		return []string{stripEpisodeAnnotation(val)}
	case []any:
		out := make([]string, 0, len(val))
		for _, item := range val {
			if s, ok := item.(string); ok {
				out = append(out, stripEpisodeAnnotation(s))
			}
		}
		return out
	}
	return nil
}

// stripEpisodeAnnotation removes parenthetical episode annotations like "(ep 5)".
func stripEpisodeAnnotation(role string) string {
	if before, _, ok := strings.Cut(role, "("); ok && before != "" {
		return strings.TrimSpace(before)
	}
	return strings.TrimSpace(role)
}

func categorizeRole(role string) string {
	if role == "" {
		return "other"
	}
	if strings.ToLower(role) == "assistant" {
		return "other"
	}
	if cat, ok := roleToCategoryMap[role]; ok {
		return cat
	}
	bestCat := "other"
	bestLen := 0
	for r, cat := range roleToCategoryMap {
		if len(r) <= 2 && strings.Contains(role, "(") {
			continue
		}
		if strings.Contains(role, r) || strings.Contains(r, role) {
			if len(r) > bestLen {
				bestCat = cat
				bestLen = len(r)
			}
		}
	}
	return bestCat
}

// RecomputeGraphs recomputes all anime graph data (staff/anime connections).
func (h *Handler) RecomputeGraphs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()

	if err := h.EnsureNeo4j(ctx); err != nil {
		httputil.Error(w, http.StatusServiceUnavailable, fmt.Sprintf("Neo4j not available: %v", err))
		return
	}

	concurrency := httputil.QueryInt(r, "concurrency", 8)
	jobLogger, runID := newOpLogger(ctx, "recompute_graphs")
	jobLogger.Info("started", "concurrency", concurrency)

	rows, err := h.PG.Query(ctx, "SELECT anilist_id FROM anime ORDER BY anilist_id")
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Query failed: %v", err))
		return
	}
	defer rows.Close()

	var animeIDs []int32
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err == nil {
			animeIDs = append(animeIDs, id)
		}
	}

	total := len(animeIDs)
	if total == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "message": "No anime found.", "runId": runID, "animeCount": 0, "durationMs": time.Since(start).Milliseconds()})
		return
	}

	go func() {
		bgCtx := context.Background()
		computed, errors := h.ComputeGraphsBatch(bgCtx, jobLogger, animeIDs, concurrency)
		jobLogger.Info("completed", "computed_count", computed, "error_count", errors, "anime_count", total, "duration_ms", time.Since(start).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":     true,
		"message":     fmt.Sprintf("Graph recomputation started for %d anime with concurrency %d. Monitor logs.", total, concurrency),
		"runId":       runID,
		"animeCount":  total,
		"concurrency": concurrency,
		"startedAt":   start.Format(time.RFC3339),
	})
}

// ComputeMissingGraphs computes graphs only for anime missing from the cache.
func (h *Handler) ComputeMissingGraphs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()

	if err := h.EnsureNeo4j(ctx); err != nil {
		httputil.Error(w, http.StatusServiceUnavailable, fmt.Sprintf("Neo4j not available: %v", err))
		return
	}

	concurrency := httputil.QueryInt(r, "concurrency", 8)
	jobLogger, runID := newOpLogger(ctx, "compute_missing_graphs")
	jobLogger.Info("started", "concurrency", concurrency)

	rows, err := h.PG.Query(ctx, `
		SELECT a.anilist_id FROM anime a
		LEFT JOIN anime_graph_cache agc ON a.anilist_id = agc.anilist_id
		WHERE agc.anilist_id IS NULL
		ORDER BY a.anilist_id`)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Query failed: %v", err))
		return
	}
	defer rows.Close()

	var missing []int32
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err == nil {
			missing = append(missing, id)
		}
	}

	total := len(missing)
	if total == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "message": "All anime graphs are cached.", "runId": runID, "animeCount": 0, "durationMs": time.Since(start).Milliseconds()})
		return
	}

	go func() {
		bgCtx := context.Background()
		computed, errors := h.ComputeGraphsBatch(bgCtx, jobLogger, missing, concurrency)
		jobLogger.Info("completed", "computed_count", computed, "error_count", errors, "anime_count", total, "duration_ms", time.Since(start).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    fmt.Sprintf("Computing %d missing graphs. Monitor logs.", total),
		"runId":      runID,
		"animeCount": total,
		"startedAt":  start.Format(time.RFC3339),
	})
}

// ComputeGraphsBatch computes graphs for the given anime IDs with bounded concurrency.
func (h *Handler) ComputeGraphsBatch(ctx context.Context, jobLogger *slog.Logger, animeIDs []int32, concurrency int) (computed, errors int) {
	var computedCount, errorCount atomic.Int64
	sem := make(chan struct{}, concurrency)
	var wg gosync.WaitGroup

	var graphBatch []graphResult
	var batchMu gosync.Mutex
	const batchSize = 50

	if jobLogger == nil {
		jobLogger = logger.With("operation", "compute_graphs_batch_internal")
	}

	for i, id := range animeIDs {
		sem <- struct{}{}
		wg.Add(1)

		go func(anilistID int32, idx int) {
			defer wg.Done()
			defer func() { <-sem }()

			session := h.Neo4j.NewSession(ctx, shared.NeoSessionConfig())
			defer func() { _ = session.Close(ctx) }()

			graphData, err := h.computeSingleGraph(ctx, session, anilistID)
			if err != nil {
				errorCount.Add(1)
				if idx%100 == 0 {
					jobLogger.Warn("graph compute error", "anilist_id", anilistID, "error", err)
				}
				return
			}
			if graphData == nil {
				return
			}

			computedCount.Add(1)

			batchMu.Lock()
			graphBatch = append(graphBatch, graphResult{AnilistID: anilistID, GraphData: graphData})

			if len(graphBatch) >= batchSize {
				batch := make([]graphResult, len(graphBatch))
				copy(batch, graphBatch)
				graphBatch = graphBatch[:0]
				batchMu.Unlock()

				h.insertGraphBatch(ctx, jobLogger, batch)
			} else {
				batchMu.Unlock()
			}

			if idx > 0 && idx%100 == 0 {
				jobLogger.Info("graph compute progress", "processed_count", idx, "anime_count", len(animeIDs))
			}
		}(id, i)
	}

	wg.Wait()

	batchMu.Lock()
	if len(graphBatch) > 0 {
		h.insertGraphBatch(ctx, jobLogger, graphBatch)
	}
	batchMu.Unlock()

	return int(computedCount.Load()), int(errorCount.Load())
}

type graphResult struct {
	AnilistID int32
	GraphData any
}

func (h *Handler) computeSingleGraph(ctx context.Context, session neo4j.SessionWithContext, anilistID int32) (any, error) {
	result, err := session.Run(ctx, `
		MATCH (centerAnime:Anime {anilistId: $anilistId})
		OPTIONAL MATCH (centerAnime)<-[r1:WORKED_ON]-(staff:Staff)
		WITH centerAnime,
			collect(DISTINCT {
				staff_id: staff.staff_id, name_en: staff.name_en,
				name_ja: staff.name_ja, image: staff.image, role: r1.role
			}) as staffConnections,
			collect(DISTINCT staff.staff_id) as staffIds
		CALL {
			WITH staffIds, centerAnime
			OPTIONAL MATCH (s:Staff)-[r:WORKED_ON]->(relatedAnime:Anime)
			WHERE s.staff_id IN staffIds AND relatedAnime.anilistId <> centerAnime.anilistId
			WITH relatedAnime, count(DISTINCT s) as sharedCount,
				collect({
					anime: relatedAnime {.anilistId, .title, .coverImage, .format, .averageScore, .seasonYear, .season},
					staff_id: s.staff_id, name_en: s.name_en, name_ja: s.name_ja, role: r.role
				}) as connections
			WITH [group IN collect(CASE
				WHEN relatedAnime IS NOT NULL AND sharedCount >= 2 THEN connections
				ELSE null
			END) WHERE group IS NOT NULL] as connectionGroups
			UNWIND CASE
				WHEN size(connectionGroups) = 0 THEN [null]
				ELSE connectionGroups
			END as connectionGroup
			UNWIND CASE
				WHEN connectionGroup IS NULL THEN [null]
				ELSE connectionGroup
			END as conn
			RETURN [item IN collect(DISTINCT CASE
				WHEN conn IS NULL THEN null
				ELSE {
					anime: conn.anime,
					staff: {staff_id: conn.staff_id, name_en: conn.name_en, name_ja: conn.name_ja},
					role: conn.role
				}
			END) WHERE item IS NOT NULL] as relatedConnections
		}
		RETURN centerAnime {.anilistId, .title, .coverImage, .format, .averageScore, .seasonYear, .season} as centerAnime,
			staffConnections, relatedConnections`,
		map[string]any{"anilistId": int64(anilistID)})
	if err != nil {
		return nil, err
	}

	record, err := result.Single(ctx)
	if err != nil {
		return nil, nil
	}

	centerRaw, _ := record.Get("centerAnime")
	centerMap, ok := centerRaw.(map[string]any)
	if !ok {
		return nil, nil
	}

	centerID := fmt.Sprintf("anime-%v", centerMap["anilistId"])

	nodes := []map[string]any{{
		"id":           centerID,
		"label":        centerMap["title"],
		"type":         "anime",
		"image":        centerMap["coverImage"],
		"group":        "center",
		"format":       centerMap["format"],
		"averageScore": centerMap["averageScore"],
		"seasonYear":   centerMap["seasonYear"],
		"season":       centerMap["season"],
	}}

	links := []map[string]any{}

	staffRaw, _ := record.Get("staffConnections")
	staffList, _ := staffRaw.([]any)

	type centerStaffConn struct {
		name  string
		image any
		roles []string
		cat   string
		group string
	}

	staffNodeIDs := map[string]bool{}
	centerStaffConns := map[string]*centerStaffConn{}
	centerStaffOrder := []string{}
	for _, s := range staffList {
		sm, ok := s.(map[string]any)
		if !ok {
			continue
		}
		staffID := fmt.Sprintf("staff-%v", sm["staff_id"])
		roles := extractAllRoles(sm["role"])
		primaryRole := ""
		if len(roles) > 0 {
			primaryRole = roles[0]
		}
		cat := categorizeRole(primaryRole)
		group := categoryToGroup[cat]
		conn, exists := centerStaffConns[staffID]
		if !exists {
			name := ""
			if en, _ := sm["name_en"].(string); en != "" {
				name = en
			} else if ja, _ := sm["name_ja"].(string); ja != "" {
				name = ja
			}
			conn = &centerStaffConn{
				name:  name,
				image: sm["image"],
				cat:   cat,
				group: group,
			}
			centerStaffConns[staffID] = conn
			centerStaffOrder = append(centerStaffOrder, staffID)
		}
		seenRoles := make(map[string]bool, len(conn.roles))
		for _, existingRole := range conn.roles {
			seenRoles[existingRole] = true
		}
		for _, role := range roles {
			if role == "" || seenRoles[role] {
				continue
			}
			conn.roles = append(conn.roles, role)
			seenRoles[role] = true
		}

		if !staffNodeIDs[staffID] {
			staffNodeIDs[staffID] = true
			nodes = append(nodes, map[string]any{
				"id":       staffID,
				"label":    conn.name,
				"type":     "staff",
				"image":    conn.image,
				"group":    conn.group,
				"category": conn.cat,
			})
		}
	}
	for _, staffID := range centerStaffOrder {
		conn := centerStaffConns[staffID]
		links = append(links, map[string]any{
			"source":   staffID,
			"target":   centerID,
			"role":     conn.roles,
			"type":     "anime-staff",
			"category": conn.cat,
		})
	}

	relatedRaw, _ := record.Get("relatedConnections")
	relatedList, _ := relatedRaw.([]any)

	relatedAnimeNodes := map[string]bool{}
	type connKey struct{ animeID, staffID string }
	// Deduplicate (anime, staff) pairs — pick first role for categorization
	seenConns := map[connKey]bool{}

	for _, rc := range relatedList {
		rcm, ok := rc.(map[string]any)
		if !ok {
			continue
		}
		animeMap, _ := rcm["anime"].(map[string]any)
		staffMap, _ := rcm["staff"].(map[string]any)
		roles := extractAllRoles(rcm["role"])
		if animeMap == nil || staffMap == nil {
			continue
		}

		animeNodeID := fmt.Sprintf("anime-%v", animeMap["anilistId"])
		staffNodeID := fmt.Sprintf("staff-%v", staffMap["staff_id"])

		if !relatedAnimeNodes[animeNodeID] {
			relatedAnimeNodes[animeNodeID] = true
			nodes = append(nodes, map[string]any{
				"id":           animeNodeID,
				"label":        animeMap["title"],
				"type":         "anime",
				"image":        animeMap["coverImage"],
				"group":        "related",
				"format":       animeMap["format"],
				"averageScore": animeMap["averageScore"],
				"seasonYear":   animeMap["seasonYear"],
				"season":       animeMap["season"],
			})
		}

		key := connKey{animeNodeID, staffNodeID}
		if seenConns[key] {
			continue
		}
		seenConns[key] = true

		primaryRole := ""
		if len(roles) > 0 {
			primaryRole = roles[0]
		}
		cat := categorizeRole(primaryRole)
		links = append(links, map[string]any{
			"source":   staffNodeID,
			"target":   animeNodeID,
			"role":     roles,
			"type":     "anime-staff",
			"category": cat,
		})
	}

	// Batch-lookup franchise_id from Postgres and attach to anime nodes.
	var anilistIDs []int64
	for _, n := range nodes {
		if n["type"] == "anime" {
			idStr := strings.TrimPrefix(n["id"].(string), "anime-")
			if id, err := strconv.ParseInt(idStr, 10, 64); err == nil {
				anilistIDs = append(anilistIDs, id)
			}
		}
	}
	if len(anilistIDs) > 0 {
		franchiseMap := map[int64]int64{}
		// Pull the canonical display title from Postgres using the same coalesce the
		// /anime/:id endpoint uses, so graph node labels match the overlay/detail page
		// instead of Neo4j's (potentially divergent) bare .title property.
		titleMap := map[int64]string{}
		frows, err := h.PG.Query(ctx,
			`SELECT anilist_id, franchise_id,
				COALESCE(NULLIF(title_english, ''), title_romaji, title) AS title
			 FROM anime WHERE anilist_id = ANY($1)`,
			anilistIDs)
		if err == nil {
			defer frows.Close()
			for frows.Next() {
				var aid int64
				var fid *int64
				var title string
				if err := frows.Scan(&aid, &fid, &title); err == nil {
					if fid != nil {
						franchiseMap[aid] = *fid
					}
					if title != "" {
						titleMap[aid] = title
					}
				}
			}
		}
		for _, n := range nodes {
			if n["type"] == "anime" {
				idStr := strings.TrimPrefix(n["id"].(string), "anime-")
				if id, err := strconv.ParseInt(idStr, 10, 64); err == nil {
					if fid, ok := franchiseMap[id]; ok {
						n["franchiseId"] = fid
					}
					if title, ok := titleMap[id]; ok {
						n["label"] = title
					}
				}
			}
		}
	}

	return map[string]any{
		"nodes":  nodes,
		"links":  links,
		"center": centerID,
	}, nil
}

func (h *Handler) insertGraphBatch(ctx context.Context, jobLogger *slog.Logger, batch []graphResult) {
	if len(batch) == 0 {
		return
	}

	// Dedupe by anilist_id — the same ID can legitimately appear twice in a
	// batch (e.g. a new anime that's also tied to a changed staff member),
	// and Postgres rejects ON CONFLICT DO UPDATE that touches the same row
	// twice in one statement (SQLSTATE 21000).
	seen := make(map[int32]int, len(batch))
	for i, g := range batch {
		seen[g.AnilistID] = i
	}
	ids := make([]int32, 0, len(seen))
	jsonData := make([]string, 0, len(seen))
	for _, i := range seen {
		g := batch[i]
		graphMap, _ := g.GraphData.(map[string]any)
		compact := graphpayload.CompactLoose(graphMap)
		j, _ := json.Marshal(compact)
		ids = append(ids, g.AnilistID)
		jsonData = append(jsonData, string(j))
	}

	_, err := h.PG.Exec(ctx, `
		INSERT INTO anime_graph_cache (anilist_id, graph_data)
		SELECT * FROM unnest($1::int[], $2::jsonb[])
		ON CONFLICT (anilist_id) DO UPDATE SET graph_data = EXCLUDED.graph_data`,
		ids, jsonData)
	if err != nil {
		jobLogger.Error("graph batch insert failed", "error", err, "batch_count", len(batch))
	}
}

// RemoveADRRoles removes ADR-related roles from Neo4j.
func (h *Handler) RemoveADRRoles(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()
	jobLogger, runID := newOpLogger(ctx, "remove_adr_roles")

	if h.Neo4j == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "Neo4j not available")
		return
	}

	session := h.Neo4j.NewSession(ctx, shared.NeoSessionConfig())
	defer func() { _ = session.Close(ctx) }()

	jobLogger.Info("started")

	result, err := session.Run(ctx, `
		MATCH (s:Staff)-[r:WORKED_ON]->(a:Anime)
		WHERE r.role CONTAINS 'ADR' OR r.role CONTAINS 'Adr'
		DELETE r
		RETURN count(r) as deleted`, nil)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed: %v", err))
		return
	}

	var deleted int64
	if result.Next(ctx) {
		record := result.Record()
		if v, ok := record.Get("deleted"); ok {
			deleted = shared.NeoInt(v)
		}
	}

	orphanResult, err := session.Run(ctx, `
		MATCH (s:Staff)
		WHERE NOT (s)-[:WORKED_ON]->()
		DELETE s
		RETURN count(s) as deleted`, nil)
	var orphansDeleted int64
	if err == nil && orphanResult.Next(ctx) {
		record := orphanResult.Record()
		if v, ok := record.Get("deleted"); ok {
			orphansDeleted = shared.NeoInt(v)
		}
	}

	duration := time.Since(start)
	jobLogger.Info("completed", "relationship_count", deleted, "orphan_staff_count", orphansDeleted, "duration_ms", duration.Milliseconds())

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":           true,
		"message":           "ADR roles removed",
		"runId":             runID,
		"relationshipCount": deleted,
		"orphanStaffCount":  orphansDeleted,
		"durationMs":        duration.Milliseconds(),
	})
}

// UpdateDates updates anime start/end dates from CSV via Neo4j.
func (h *Handler) UpdateDates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()
	jobLogger, runID := newOpLogger(ctx, "update_dates")

	if h.Neo4j == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "Neo4j not available")
		return
	}

	session := h.Neo4j.NewSession(ctx, shared.NeoSessionConfig())
	defer func() { _ = session.Close(ctx) }()

	jobLogger.Info("started")

	result, err := session.Run(ctx, `
		MATCH (a:Anime)
		WHERE a.startDate_year IS NOT NULL
		SET a.start_date = date({year: a.startDate_year,
			month: CASE WHEN a.startDate_month IS NOT NULL AND a.startDate_month >= 1 AND a.startDate_month <= 12 THEN a.startDate_month ELSE 1 END,
			day: CASE WHEN a.startDate_day IS NOT NULL AND a.startDate_day >= 1 AND a.startDate_day <= 28 THEN a.startDate_day ELSE 1 END})
		RETURN count(a) as updated`, nil)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed: %v", err))
		return
	}

	var updated int64
	if result.Next(ctx) {
		record := result.Record()
		if v, ok := record.Get("updated"); ok {
			updated = shared.NeoInt(v)
		}
	}

	duration := time.Since(start)
	jobLogger.Info("completed", "updated_count", updated, "duration_ms", duration.Milliseconds())
	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":      true,
		"message":      fmt.Sprintf("Updated dates for %d anime", updated),
		"runId":        runID,
		"updatedCount": updated,
		"durationMs":   duration.Milliseconds(),
	})
}

// UpdateSeasonYears sets seasonYear from startDate.year where missing.
func (h *Handler) UpdateSeasonYears(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()
	jobLogger, runID := newOpLogger(ctx, "update_season_years")

	if h.Neo4j == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "Neo4j not available")
		return
	}

	session := h.Neo4j.NewSession(ctx, shared.NeoSessionConfig())
	defer func() { _ = session.Close(ctx) }()

	result, err := session.Run(ctx, `
		MATCH (a:Anime)
		WHERE a.seasonYear IS NULL AND a.startDate_year IS NOT NULL
		SET a.seasonYear = a.startDate_year
		RETURN count(a) as updated`, nil)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed: %v", err))
		return
	}

	var updated int64
	if result.Next(ctx) {
		record := result.Record()
		if v, ok := record.Get("updated"); ok {
			updated = shared.NeoInt(v)
		}
	}

	duration := time.Since(start)
	jobLogger.Info("completed", "updated_count", updated, "duration_ms", duration.Milliseconds())
	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":      true,
		"message":      fmt.Sprintf("Updated season years for %d anime", updated),
		"runId":        runID,
		"updatedCount": updated,
		"durationMs":   duration.Milliseconds(),
	})
}

// LoadCSVData loads full CSV data into Neo4j.
func (h *Handler) LoadCSVData(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()
	jobLogger, runID := newOpLogger(ctx, "load_csv_data")

	if h.Neo4j == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "Neo4j not available")
		return
	}

	session := h.Neo4j.NewSession(ctx, shared.NeoSessionConfig())
	defer func() { _ = session.Close(ctx) }()

	jobLogger.Info("started")

	loadQueries := []struct {
		name  string
		query string
	}{
		{"anime", `CALL apoc.periodic.iterate(
			"LOAD CSV WITH HEADERS FROM 'file:///media_delta.csv' AS row RETURN row",
			"MERGE (a:Anime {anilistId: toInteger(row.anilistId)})
			 SET a.title = row.title, a.title_english = row.title_english,
				 a.title_romaji = row.title_romaji, a.coverImage = row.coverImage,
				 a.format = row.format, a.type = row.type,
				 a.seasonYear = toInteger(row.seasonYear), a.season = row.season,
				 a.averageScore = toFloat(row.averageScore), a.popularity = toInteger(row.popularity),
				 a.malId = toInteger(row.malId)",
			{batchSize: 5000, parallel: false})`},
		{"staff", `CALL apoc.periodic.iterate(
			"LOAD CSV WITH HEADERS FROM 'file:///staff_delta.csv' AS row RETURN row",
			"MERGE (s:Staff {staff_id: toInteger(row.staff_id)})
			 SET s.name_en = row.name_en, s.name_ja = row.name_ja, s.image = row.image",
			{batchSize: 5000, parallel: false})`},
		{"edges", `CALL apoc.periodic.iterate(
			"LOAD CSV WITH HEADERS FROM 'file:///media_staff_edges_delta.csv' AS row RETURN row",
			"MATCH (a:Anime {anilistId: toInteger(row.anilistId)})
			 MATCH (s:Staff {staff_id: toInteger(row.staff_id)})
			 MERGE (s)-[r:WORKED_ON]->(a)
			 SET r.role = row.role",
			{batchSize: 5000, parallel: false})`},
	}

	results := map[string]any{}
	for _, lq := range loadQueries {
		_, err := session.Run(ctx, lq.query, nil)
		if err != nil {
			results[lq.name] = map[string]any{"error": err.Error()}
			jobLogger.Error("Neo4j CSV load failed", "load", lq.name, "error", err)
		} else {
			results[lq.name] = map[string]any{"success": true}
			jobLogger.Info("Neo4j CSV load complete", "load", lq.name)
		}
	}

	duration := time.Since(start)
	jobLogger.Info("completed", "duration_ms", duration.Milliseconds())
	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    "CSV data loaded into Neo4j",
		"runId":      runID,
		"durationMs": duration.Milliseconds(),
		"results":    results,
	})
}

// MigrateToPostgres orchestrates Neo4j → CSV → PostgreSQL migration.
// Note: CSVExporter must be set before calling this.
type CSVExporter interface {
	ExportNeo4jToCSV(w http.ResponseWriter, r *http.Request)
}

// SetCSVExporter sets the CSV exporter for MigrateToPostgres.
var csvExporter CSVExporter

// SetCSVExporter registers the CSV handler for cross-package calls.
func SetCSVExporter(e CSVExporter) {
	csvExporter = e
}

func (h *Handler) MigrateToPostgres(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	jobLogger, runID := newOpLogger(r.Context(), "migrate_to_postgres")
	jobLogger.Info("started")

	if csvExporter != nil {
		csvExporter.ExportNeo4jToCSV(w, r)
	} else {
		httputil.Error(w, http.StatusInternalServerError, "CSV exporter not configured")
		return
	}

	duration := time.Since(start)
	jobLogger.Info("completed", "duration_ms", duration.Milliseconds())
	w.Header().Set("X-Admin-Run-ID", runID)
}

// ExtractColors extracts dominant colors from anime cover images.
func (h *Handler) ExtractColors(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()
	jobLogger, runID := newOpLogger(ctx, "extract_colors")

	if h.Neo4j == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "Neo4j not available")
		return
	}

	session := h.Neo4j.NewSession(ctx, shared.NeoSessionConfig())
	defer func() { _ = session.Close(ctx) }()

	result, err := session.Run(ctx,
		"MATCH (a:Anime) WHERE a.coverImage IS NOT NULL AND a.dominantColors IS NULL RETURN count(a) as count", nil)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed: %v", err))
		return
	}

	var count int64
	if result.Next(ctx) {
		record := result.Record()
		if v, ok := record.Get("count"); ok {
			count = shared.NeoInt(v)
		}
	}

	duration := time.Since(start)
	jobLogger.Info("completed", "anime_count", count, "duration_ms", duration.Milliseconds())
	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    fmt.Sprintf("Color extraction queued for %d anime. This feature requires image processing (k-means) — run as separate job.", count),
		"runId":      runID,
		"animeCount": count,
		"durationMs": duration.Milliseconds(),
	})
}
