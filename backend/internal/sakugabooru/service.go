package sakugabooru

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"

	pb "anigraph/backend/gen/anigraph/v1"
	"anigraph/backend/internal/csvutil"
	"anigraph/backend/internal/logging"
)

var logger = logging.Component("sakugabooru_service")

// Service implements the SakugabooruService ConnectRPC handler.
type Service struct{}

func NewService() *Service {
	return &Service{}
}

// MatchTags downloads Sakugabooru tags and matches them to anime/staff.
func (s *Service) MatchTags(
	ctx context.Context,
	req *connect.Request[pb.MatchTagsRequest],
	stream *connect.ServerStream[pb.MatchTagsResponse],
) error {
	startTime := time.Now()

	// Create temp dir for I/O files.
	tmpDir, err := os.MkdirTemp("", "sakuga-match-*")
	if err != nil {
		return connect.NewError(connect.CodeInternal, fmt.Errorf("temp dir: %w", err))
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Write anime input CSV.
	animeFile := filepath.Join(tmpDir, "anime_input.csv")
	if err := writeAnimeInputCSV(animeFile, req.Msg.GetAnime()); err != nil {
		return connect.NewError(connect.CodeInternal, fmt.Errorf("write anime CSV: %w", err))
	}

	// Write staff input CSV.
	staffFile := filepath.Join(tmpDir, "staff_input.csv")
	if err := writeStaffInputCSV(staffFile, req.Msg.GetStaff()); err != nil {
		return connect.NewError(connect.CodeInternal, fmt.Errorf("write staff CSV: %w", err))
	}

	outDir := filepath.Join(tmpDir, "out")
	_ = os.MkdirAll(outDir, 0755)

	// Run sakugabooru_match binary.
	if err := csvutil.RunPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "sakugabooru_match",
		Args: []string{
			fmt.Sprintf("-anime=%s", animeFile),
			fmt.Sprintf("-staff=%s", staffFile),
			fmt.Sprintf("-out=%s", outDir),
		},
		OnStderr: func(line string) {
			_ = stream.Send(&pb.MatchTagsResponse{
				Payload: &pb.MatchTagsResponse_Progress{
					Progress: &pb.ProgressUpdate{
						Phase:       "matching",
						Message:     line,
						ElapsedSecs: time.Since(startTime).Seconds(),
					},
				},
			})
		},
	}, nil); err != nil {
		return connect.NewError(connect.CodeInternal, err)
	}

	// Read anime matches.
	animeMatches, err := readAnimeMatches(filepath.Join(outDir, "anime_matches.csv"))
	if err != nil {
		logger.Warn("anime matches read failed", "path", filepath.Join(outDir, "anime_matches.csv"), "error", err)
	}

	// Read staff matches.
	staffMatches, err := readStaffMatches(filepath.Join(outDir, "staff_matches.csv"))
	if err != nil {
		logger.Warn("staff matches read failed", "path", filepath.Join(outDir, "staff_matches.csv"), "error", err)
	}

	// Send results batch.
	if err := stream.Send(&pb.MatchTagsResponse{
		Payload: &pb.MatchTagsResponse_Results{
			Results: &pb.MatchTagsBatch{
				AnimeMatches: animeMatches,
				StaffMatches: staffMatches,
			},
		},
	}); err != nil {
		return err
	}

	// Count stats.
	animeFound, animeUnmatched := 0, 0
	for _, m := range animeMatches {
		if m.Found {
			animeFound++
		} else {
			animeUnmatched++
		}
	}
	staffFound, staffUnmatched := 0, 0
	for _, m := range staffMatches {
		if m.Found {
			staffFound++
		} else {
			staffUnmatched++
		}
	}

	return stream.Send(&pb.MatchTagsResponse{
		Payload: &pb.MatchTagsResponse_Complete{
			Complete: &pb.MatchTagsComplete{
				AnimeMatched:   int32(animeFound),
				AnimeUnmatched: int32(animeUnmatched),
				StaffMatched:   int32(staffFound),
				StaffUnmatched: int32(staffUnmatched),
				DurationSecs:   time.Since(startTime).Seconds(),
			},
		},
	})
}

// FetchPosts fetches Sakugabooru posts for matched tags.
func (s *Service) FetchPosts(
	ctx context.Context,
	req *connect.Request[pb.FetchPostsRequest],
	stream *connect.ServerStream[pb.FetchPostsResponse],
) error {
	startTime := time.Now()

	tmpDir, err := os.MkdirTemp("", "sakuga-posts-*")
	if err != nil {
		return connect.NewError(connect.CodeInternal, fmt.Errorf("temp dir: %w", err))
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Write anime tags input.
	animeTagsFile := filepath.Join(tmpDir, "anime_tags.csv")
	writeAnimeTagsCSV(animeTagsFile, req.Msg.GetAnimeTags())

	// Write staff tags input.
	staffTagsFile := filepath.Join(tmpDir, "staff_tags.csv")
	writeStaffTagsCSV(staffTagsFile, req.Msg.GetStaffTags())

	outDir := filepath.Join(tmpDir, "out")
	_ = os.MkdirAll(outDir, 0755)

	if err := csvutil.RunPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "sakugabooru_posts",
		Args: []string{
			fmt.Sprintf("-anime=%s", animeTagsFile),
			fmt.Sprintf("-staff=%s", staffTagsFile),
			fmt.Sprintf("-out=%s", outDir),
		},
		OnStderr: func(line string) {
			_ = stream.Send(&pb.FetchPostsResponse{
				Payload: &pb.FetchPostsResponse_Progress{
					Progress: &pb.ProgressUpdate{
						Phase:       "fetching_posts",
						Message:     line,
						ElapsedSecs: time.Since(startTime).Seconds(),
					},
				},
			})
		},
	}, nil); err != nil {
		return connect.NewError(connect.CodeInternal, err)
	}

	// Read output CSVs.
	posts, _ := readPostsCSV(filepath.Join(outDir, "sakugabooru_posts.csv"))
	animeLinks, _ := readAnimePostLinks(filepath.Join(outDir, "sakugabooru_anime_posts.csv"))
	staffLinks, _ := readStaffPostLinks(filepath.Join(outDir, "sakugabooru_staff_posts.csv"))

	if err := stream.Send(&pb.FetchPostsResponse{
		Payload: &pb.FetchPostsResponse_Results{
			Results: &pb.FetchPostsBatch{
				Posts:      posts,
				AnimeLinks: animeLinks,
				StaffLinks: staffLinks,
			},
		},
	}); err != nil {
		return err
	}

	return stream.Send(&pb.FetchPostsResponse{
		Payload: &pb.FetchPostsResponse_Complete{
			Complete: &pb.FetchPostsComplete{
				TotalPosts:   int32(len(posts)),
				AnimeLinks:   int32(len(animeLinks)),
				StaffLinks:   int32(len(staffLinks)),
				DurationSecs: time.Since(startTime).Seconds(),
			},
		},
	})
}

// MatchTagsInput holds inputs for direct tag matching.
type AnimeMatchInput struct {
	AnilistID    int32
	TitleEnglish string
	TitleRomaji  string
	Synonyms     []string
}

type StaffMatchInput struct {
	StaffID          int32
	NameEn           string
	NameJa           string
	AlternativeNames []string
}

type AnimeMatchResult struct {
	AnilistID      int32
	SakugabooruTag string
	PostCount      int32
	Found          bool
	Method         string
}

type StaffMatchResult struct {
	StaffID        int32
	SakugabooruTag string
	PostCount      int32
	TagType        string
	Found          bool
	Method         string
}

type MatchTagsResult struct {
	AnimeMatches []AnimeMatchResult
	StaffMatches []StaffMatchResult
}

// RunMatchTags runs the sakugabooru_match binary directly.
func (s *Service) RunMatchTags(ctx context.Context, anime []AnimeMatchInput, staff []StaffMatchInput) (*MatchTagsResult, error) {
	tmpDir, err := os.MkdirTemp("", "sakuga-match-*")
	if err != nil {
		return nil, fmt.Errorf("temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Write anime input CSV.
	animeFile := filepath.Join(tmpDir, "anime_input.csv")
	if err := writeAnimeInputCSVDirect(animeFile, anime); err != nil {
		return nil, fmt.Errorf("write anime CSV: %w", err)
	}

	// Write staff input CSV.
	staffFile := filepath.Join(tmpDir, "staff_input.csv")
	if err := writeStaffInputCSVDirect(staffFile, staff); err != nil {
		return nil, fmt.Errorf("write staff CSV: %w", err)
	}

	outDir := filepath.Join(tmpDir, "out")
	_ = os.MkdirAll(outDir, 0755)

	if err := csvutil.RunPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "sakugabooru_match",
		Args: []string{
			fmt.Sprintf("-anime=%s", animeFile),
			fmt.Sprintf("-staff=%s", staffFile),
			fmt.Sprintf("-out=%s", outDir),
		},
		OnStderr: func(line string) { logger.Info("sakugabooru match progress", "line", line) },
	}, nil); err != nil {
		return nil, err
	}

	result := &MatchTagsResult{}

	// Read anime matches.
	pbAnimeMatches, err := readAnimeMatches(filepath.Join(outDir, "anime_matches.csv"))
	if err != nil {
		logger.Warn("anime matches read failed", "path", filepath.Join(outDir, "anime_matches.csv"), "error", err)
	}
	for _, m := range pbAnimeMatches {
		result.AnimeMatches = append(result.AnimeMatches, AnimeMatchResult{
			AnilistID:      m.AnilistId,
			SakugabooruTag: m.SakugabooruTag,
			PostCount:      m.PostCount,
			Found:          m.Found,
			Method:         m.Method,
		})
	}

	// Read staff matches.
	pbStaffMatches, err := readStaffMatches(filepath.Join(outDir, "staff_matches.csv"))
	if err != nil {
		logger.Warn("staff matches read failed", "path", filepath.Join(outDir, "staff_matches.csv"), "error", err)
	}
	for _, m := range pbStaffMatches {
		result.StaffMatches = append(result.StaffMatches, StaffMatchResult{
			StaffID:        m.StaffId,
			SakugabooruTag: m.SakugabooruTag,
			PostCount:      m.PostCount,
			TagType:        m.TagType,
			Found:          m.Found,
			Method:         m.Method,
		})
	}

	return result, nil
}

// FetchPostsInput holds tag inputs for post fetching.
type AnimeTagInput struct {
	AnilistID      int32
	SakugabooruTag string
}

type StaffTagInput struct {
	StaffID        int32
	SakugabooruTag string
}

type PostResult struct {
	PostID     int32
	FileURL    string
	PreviewURL string
	Source     string
	Rating     string
	FileExt    string
	Score      int32
	CreatedAt  string
}

type AnimePostLinkResult struct {
	AnilistID int32
	PostID    int32
}

type StaffPostLinkResult struct {
	StaffID int32
	PostID  int32
}

type FetchPostsResult struct {
	Posts      []PostResult
	AnimeLinks []AnimePostLinkResult
	StaffLinks []StaffPostLinkResult
}

// RunFetchPosts runs the sakugabooru_posts binary directly.
func (s *Service) RunFetchPosts(ctx context.Context, animeTags []AnimeTagInput, staffTags []StaffTagInput) (*FetchPostsResult, error) {
	tmpDir, err := os.MkdirTemp("", "sakuga-posts-*")
	if err != nil {
		return nil, fmt.Errorf("temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	animeTagsFile := filepath.Join(tmpDir, "anime_tags.csv")
	writeAnimeTagsCSVDirect(animeTagsFile, animeTags)

	staffTagsFile := filepath.Join(tmpDir, "staff_tags.csv")
	writeStaffTagsCSVDirect(staffTagsFile, staffTags)

	outDir := filepath.Join(tmpDir, "out")
	_ = os.MkdirAll(outDir, 0755)

	if err := csvutil.RunPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "sakugabooru_posts",
		Args: []string{
			fmt.Sprintf("-anime=%s", animeTagsFile),
			fmt.Sprintf("-staff=%s", staffTagsFile),
			fmt.Sprintf("-out=%s", outDir),
		},
		OnStderr: func(line string) { logger.Info("sakugabooru posts progress", "line", line) },
	}, nil); err != nil {
		return nil, err
	}

	result := &FetchPostsResult{}

	pbPosts, _ := readPostsCSV(filepath.Join(outDir, "sakugabooru_posts.csv"))
	for _, p := range pbPosts {
		result.Posts = append(result.Posts, PostResult{
			PostID:     p.PostId,
			FileURL:    p.FileUrl,
			PreviewURL: p.PreviewUrl,
			Source:     p.Source,
			Rating:     p.Rating,
			FileExt:    p.FileExt,
			Score:      p.Score,
			CreatedAt:  p.CreatedAt,
		})
	}

	pbAnimeLinks, _ := readAnimePostLinks(filepath.Join(outDir, "sakugabooru_anime_posts.csv"))
	for _, l := range pbAnimeLinks {
		result.AnimeLinks = append(result.AnimeLinks, AnimePostLinkResult{
			AnilistID: l.AnilistId,
			PostID:    l.PostId,
		})
	}

	pbStaffLinks, _ := readStaffPostLinks(filepath.Join(outDir, "sakugabooru_staff_posts.csv"))
	for _, l := range pbStaffLinks {
		result.StaffLinks = append(result.StaffLinks, StaffPostLinkResult{
			StaffID: l.StaffId,
			PostID:  l.PostId,
		})
	}

	return result, nil
}

func writeAnimeInputCSVDirect(path string, entries []AnimeMatchInput) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"anilist_id", "title_english", "title_romaji", "synonyms"})
	for _, e := range entries {
		_ = w.Write([]string{
			fmt.Sprintf("%d", e.AnilistID),
			e.TitleEnglish,
			e.TitleRomaji,
			strings.Join(e.Synonyms, "|"),
		})
	}
	w.Flush()
	return w.Error()
}

func writeStaffInputCSVDirect(path string, entries []StaffMatchInput) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"staff_id", "name_en", "name_ja", "alternative_names"})
	for _, e := range entries {
		_ = w.Write([]string{
			fmt.Sprintf("%d", e.StaffID),
			e.NameEn,
			e.NameJa,
			strings.Join(e.AlternativeNames, "|"),
		})
	}
	w.Flush()
	return w.Error()
}

func writeAnimeTagsCSVDirect(path string, tags []AnimeTagInput) {
	f, _ := os.Create(path)
	defer func() { _ = f.Close() }()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"anilist_id", "sakugabooru_tag"})
	for _, t := range tags {
		_ = w.Write([]string{fmt.Sprintf("%d", t.AnilistID), t.SakugabooruTag})
	}
	w.Flush()
}

func writeStaffTagsCSVDirect(path string, tags []StaffTagInput) {
	f, _ := os.Create(path)
	defer func() { _ = f.Close() }()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"staff_id", "sakugabooru_tag"})
	for _, t := range tags {
		_ = w.Write([]string{fmt.Sprintf("%d", t.StaffID), t.SakugabooruTag})
	}
	w.Flush()
}

// --- File I/O helpers ---

func writeAnimeInputCSV(path string, entries []*pb.AnimeMatchInput) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"anilist_id", "title_english", "title_romaji", "synonyms"})
	for _, e := range entries {
		_ = w.Write([]string{
			fmt.Sprintf("%d", e.AnilistId),
			e.TitleEnglish,
			e.TitleRomaji,
			strings.Join(e.Synonyms, "|"),
		})
	}
	w.Flush()
	return w.Error()
}

func writeStaffInputCSV(path string, entries []*pb.StaffMatchInput) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"staff_id", "name_en", "name_ja", "alternative_names"})
	for _, e := range entries {
		_ = w.Write([]string{
			fmt.Sprintf("%d", e.StaffId),
			e.NameEn,
			e.NameJa,
			strings.Join(e.AlternativeNames, "|"),
		})
	}
	w.Flush()
	return w.Error()
}

func writeAnimeTagsCSV(path string, tags []*pb.AnimeTagInput) {
	f, _ := os.Create(path)
	defer func() { _ = f.Close() }()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"anilist_id", "sakugabooru_tag"})
	for _, t := range tags {
		_ = w.Write([]string{fmt.Sprintf("%d", t.AnilistId), t.SakugabooruTag})
	}
	w.Flush()
}

func writeStaffTagsCSV(path string, tags []*pb.StaffTagInput) {
	f, _ := os.Create(path)
	defer func() { _ = f.Close() }()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"staff_id", "sakugabooru_tag"})
	for _, t := range tags {
		_ = w.Write([]string{fmt.Sprintf("%d", t.StaffId), t.SakugabooruTag})
	}
	w.Flush()
}

func readAnimeMatches(path string) ([]*pb.AnimeMatch, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	reader := csv.NewReader(f)
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		return nil, err
	}
	colIdx := csvutil.MakeColIndex(header)

	var matches []*pb.AnimeMatch
	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			continue
		}
		matches = append(matches, &pb.AnimeMatch{
			AnilistId:      csvutil.GetInt32(record, colIdx, "anilist_id"),
			SakugabooruTag: csvutil.GetStr(record, colIdx, "sakugabooru_tag"),
			PostCount:      csvutil.GetInt32(record, colIdx, "post_count"),
			Found:          csvutil.GetStr(record, colIdx, "found") == "1",
			Method:         csvutil.GetStr(record, colIdx, "method"),
		})
	}
	return matches, nil
}

func readStaffMatches(path string) ([]*pb.StaffMatch, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	reader := csv.NewReader(f)
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		return nil, err
	}
	colIdx := csvutil.MakeColIndex(header)

	var matches []*pb.StaffMatch
	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			continue
		}
		matches = append(matches, &pb.StaffMatch{
			StaffId:        csvutil.GetInt32(record, colIdx, "staff_id"),
			SakugabooruTag: csvutil.GetStr(record, colIdx, "sakugabooru_tag"),
			PostCount:      csvutil.GetInt32(record, colIdx, "post_count"),
			TagType:        csvutil.GetStr(record, colIdx, "tag_type"),
			Found:          csvutil.GetStr(record, colIdx, "found") == "1",
			Method:         csvutil.GetStr(record, colIdx, "method"),
		})
	}
	return matches, nil
}

func readPostsCSV(path string) ([]*pb.SakugabooruPost, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	reader := csv.NewReader(f)
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		return nil, err
	}
	colIdx := csvutil.MakeColIndex(header)

	var posts []*pb.SakugabooruPost
	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			continue
		}
		posts = append(posts, &pb.SakugabooruPost{
			PostId:     csvutil.GetInt32(record, colIdx, "post_id"),
			FileUrl:    csvutil.GetStr(record, colIdx, "file_url"),
			PreviewUrl: csvutil.GetStr(record, colIdx, "preview_url"),
			Source:     csvutil.GetStr(record, colIdx, "source"),
			Rating:     csvutil.GetStr(record, colIdx, "rating"),
			FileExt:    csvutil.GetStr(record, colIdx, "file_ext"),
			Score:      csvutil.GetInt32(record, colIdx, "score"),
			CreatedAt:  csvutil.GetStr(record, colIdx, "created_at"),
		})
	}
	return posts, nil
}

func readAnimePostLinks(path string) ([]*pb.AnimePostLink, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	reader := csv.NewReader(f)
	reader.FieldsPerRecord = -1
	_, _ = reader.Read() // skip header

	var links []*pb.AnimePostLink
	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil || len(record) < 2 {
			continue
		}
		anilistID, _ := strconv.Atoi(record[0])
		postID, _ := strconv.Atoi(record[1])
		links = append(links, &pb.AnimePostLink{
			AnilistId: int32(anilistID),
			PostId:    int32(postID),
		})
	}
	return links, nil
}

func readStaffPostLinks(path string) ([]*pb.StaffPostLink, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	reader := csv.NewReader(f)
	reader.FieldsPerRecord = -1
	_, _ = reader.Read() // skip header

	var links []*pb.StaffPostLink
	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil || len(record) < 2 {
			continue
		}
		staffID, _ := strconv.Atoi(record[0])
		postID, _ := strconv.Atoi(record[1])
		links = append(links, &pb.StaffPostLink{
			StaffId: int32(staffID),
			PostId:  int32(postID),
		})
	}
	return links, nil
}
