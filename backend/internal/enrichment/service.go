package enrichment

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"

	pb "anigraph/backend/gen/anigraph/v1"
	"anigraph/backend/internal/csvutil"
	"anigraph/backend/internal/logging"
)

var logger = logging.Component("enrichment_service")

// Service implements the EnrichmentService ConnectRPC handler.
type Service struct{}

func NewService() *Service {
	return &Service{}
}

// drainBidiStream collects all items from a bidi stream until EOF.
func drainBidiStream[Req, Resp, T any](
	stream *connect.BidiStream[Req, Resp],
	extract func(*Req) []T,
) ([]T, error) {
	var items []T
	for {
		msg, err := stream.Receive()
		if err == io.EOF {
			return items, nil
		}
		if err != nil {
			return nil, err
		}
		items = append(items, extract(msg)...)
	}
}

// parseWikidataResult converts a CSV record to a WikidataResult proto.
func parseWikidataResult(record []string, colIdx map[string]int) *pb.WikidataResult {
	return &pb.WikidataResult{
		AnilistId:           csvutil.GetInt32(record, colIdx, "anilist_id"),
		WikidataQid:         csvutil.GetStr(record, colIdx, "wikidata_qid"),
		Method:              csvutil.GetStr(record, colIdx, "method"),
		WikipediaEn:         csvutil.GetStr(record, colIdx, "wikipedia_en"),
		WikipediaJa:         csvutil.GetStr(record, colIdx, "wikipedia_ja"),
		LivechartId:         csvutil.GetStr(record, colIdx, "livechart_id"),
		NotifyId:            csvutil.GetStr(record, colIdx, "notify_id"),
		TvdbId:              csvutil.GetStr(record, colIdx, "tvdb_id"),
		TmdbMovieId:         csvutil.GetStr(record, colIdx, "tmdb_movie_id"),
		TmdbTvId:            csvutil.GetStr(record, colIdx, "tmdb_tv_id"),
		TvmazeId:            csvutil.GetStr(record, colIdx, "tvmaze_id"),
		MywaifulistId:       csvutil.GetStr(record, colIdx, "mywaifulist_id"),
		UnconsentingMediaId: csvutil.GetStr(record, colIdx, "unconsenting_media_id"),
		MalId:               csvutil.GetInt32(record, colIdx, "mal_id"),
	}
}

// ─── ConnectRPC Handlers ────────────────────────────────────────────

// EnrichWikidata resolves anime to Wikidata QIDs via stdin/stdout CSV.
func (s *Service) EnrichWikidata(
	ctx context.Context,
	stream *connect.BidiStream[pb.EnrichWikidataRequest, pb.EnrichWikidataResponse],
) error {
	entries, err := drainBidiStream(stream, (*pb.EnrichWikidataRequest).GetEntries)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}

	startTime := time.Now()
	var batch []*pb.WikidataResult

	if err := csvutil.RunCSVPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "wikidata_qid",
		Args:       []string{"-sparql-workers=100"},
		InheritEnv: true,
		WriteInput: func(w io.Writer) {
			for _, e := range entries {
				_, _ = fmt.Fprintf(w, "%d,%d,%s,%s,%d,%s,%s\n",
					e.AnilistId, e.MalId,
					csvutil.EscapeField(e.TitleEnglish), csvutil.EscapeField(e.TitleRomaji),
					e.SeasonYear, e.Type, e.Format)
			}
		},
		OnStderr: func(line string) {
			_ = stream.Send(&pb.EnrichWikidataResponse{
				Payload: &pb.EnrichWikidataResponse_Progress{
					Progress: &pb.ProgressUpdate{
						Phase:       "enriching",
						Message:     line,
						ElapsedSecs: time.Since(startTime).Seconds(),
					},
				},
			})
		},
	}, func(record []string, colIdx map[string]int) {
		batch = append(batch, parseWikidataResult(record, colIdx))
		if len(batch) >= 100 {
			_ = stream.Send(&pb.EnrichWikidataResponse{
				Payload: &pb.EnrichWikidataResponse_Results{
					Results: &pb.WikidataResultBatch{Entries: batch},
				},
			})
			batch = nil
		}
	}); err != nil {
		return err
	}

	if len(batch) > 0 {
		_ = stream.Send(&pb.EnrichWikidataResponse{
			Payload: &pb.EnrichWikidataResponse_Results{
				Results: &pb.WikidataResultBatch{Entries: batch},
			},
		})
	}
	return nil
}

// BackfillWikidataProps fetches extra properties for anime that already have QIDs.
func (s *Service) BackfillWikidataProps(
	ctx context.Context,
	stream *connect.BidiStream[pb.BackfillWikidataPropsRequest, pb.BackfillWikidataPropsResponse],
) error {
	entries, err := drainBidiStream(stream, (*pb.BackfillWikidataPropsRequest).GetEntries)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}

	startTime := time.Now()
	var batch []*pb.WikidataResult

	if err := csvutil.RunCSVPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "wikidata_backfill_props",
		Args:       []string{"-sparql-workers=100"},
		InheritEnv: true,
		WriteInput: func(w io.Writer) {
			for _, e := range entries {
				_, _ = fmt.Fprintf(w, "%d,%s\n", e.AnilistId, e.WikidataQid)
			}
		},
		OnStderr: func(line string) {
			_ = stream.Send(&pb.BackfillWikidataPropsResponse{
				Payload: &pb.BackfillWikidataPropsResponse_Progress{
					Progress: &pb.ProgressUpdate{
						Phase:       "backfilling",
						Message:     line,
						ElapsedSecs: time.Since(startTime).Seconds(),
					},
				},
			})
		},
	}, func(record []string, colIdx map[string]int) {
		batch = append(batch, parseWikidataResult(record, colIdx))
		if len(batch) >= 100 {
			_ = stream.Send(&pb.BackfillWikidataPropsResponse{
				Payload: &pb.BackfillWikidataPropsResponse_Results{
					Results: &pb.WikidataResultBatch{Entries: batch},
				},
			})
			batch = nil
		}
	}); err != nil {
		return err
	}

	if len(batch) > 0 {
		_ = stream.Send(&pb.BackfillWikidataPropsResponse{
			Payload: &pb.BackfillWikidataPropsResponse_Results{
				Results: &pb.WikidataResultBatch{Entries: batch},
			},
		})
	}
	return nil
}

// BackfillMalIds maps AniList IDs to MAL IDs via public databases.
func (s *Service) BackfillMalIds(
	ctx context.Context,
	req *connect.Request[pb.BackfillMalIdsRequest],
) (*connect.Response[pb.BackfillMalIdsResponse], error) {
	ids := req.Msg.GetAnilistIds()
	if len(ids) == 0 {
		return connect.NewResponse(&pb.BackfillMalIdsResponse{}), nil
	}

	var mappings []*pb.MalIdMapping

	if err := csvutil.RunCSVPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "backfill_mal_ids",
		WriteInput: func(w io.Writer) {
			for _, id := range ids {
				_, _ = fmt.Fprintf(w, "%d\n", id)
			}
		},
	}, func(record []string, _ map[string]int) {
		if len(record) < 2 {
			return
		}
		anilistID, _ := strconv.Atoi(record[0])
		malID, _ := strconv.Atoi(record[1])
		mappings = append(mappings, &pb.MalIdMapping{
			AnilistId: int32(anilistID),
			MalId:     int32(malID),
		})
	}); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return connect.NewResponse(&pb.BackfillMalIdsResponse{
		Mappings: mappings,
		Found:    int32(len(mappings)),
		Missing:  int32(len(ids)) - int32(len(mappings)),
	}), nil
}

// ScrapeWikipediaProduction extracts "Production" sections from Wikipedia.
func (s *Service) ScrapeWikipediaProduction(
	ctx context.Context,
	stream *connect.BidiStream[pb.ScrapeWikipediaProductionRequest, pb.ScrapeWikipediaProductionResponse],
) error {
	entries, err := drainBidiStream(stream, (*pb.ScrapeWikipediaProductionRequest).GetEntries)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}

	startTime := time.Now()
	var batch []*pb.WikipediaProductionResult

	if err := csvutil.RunCSVPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "wikipedia_production",
		InheritEnv: true,
		WriteInput: func(w io.Writer) {
			_, _ = fmt.Fprintln(w, "anilist_id,wikipedia_en")
			for _, e := range entries {
				_, _ = fmt.Fprintf(w, "%d,%s\n", e.AnilistId, csvutil.EscapeField(e.WikipediaEn))
			}
		},
		OnStderr: func(line string) {
			_ = stream.Send(&pb.ScrapeWikipediaProductionResponse{
				Payload: &pb.ScrapeWikipediaProductionResponse_Progress{
					Progress: &pb.ProgressUpdate{
						Phase:       "scraping_wikipedia",
						Message:     line,
						ElapsedSecs: time.Since(startTime).Seconds(),
					},
				},
			})
		},
	}, func(record []string, colIdx map[string]int) {
		batch = append(batch, &pb.WikipediaProductionResult{
			AnilistId:      csvutil.GetInt32(record, colIdx, "anilist_id"),
			WikipediaUrl:   csvutil.GetStr(record, colIdx, "wikipedia_url"),
			ProductionHtml: csvutil.GetStr(record, colIdx, "production_html"),
		})
		if len(batch) >= 50 {
			_ = stream.Send(&pb.ScrapeWikipediaProductionResponse{
				Payload: &pb.ScrapeWikipediaProductionResponse_Results{
					Results: &pb.WikipediaProductionBatch{Entries: batch},
				},
			})
			batch = nil
		}
	}); err != nil {
		return err
	}

	if len(batch) > 0 {
		_ = stream.Send(&pb.ScrapeWikipediaProductionResponse{
			Payload: &pb.ScrapeWikipediaProductionResponse_Results{
				Results: &pb.WikipediaProductionBatch{Entries: batch},
			},
		})
	}
	return nil
}

// EnrichStaffAlternativeNames fetches staff alternative names from AniList.
func (s *Service) EnrichStaffAlternativeNames(
	ctx context.Context,
	stream *connect.BidiStream[pb.EnrichStaffAlternativeNamesRequest, pb.EnrichStaffAlternativeNamesResponse],
) error {
	staffIDs, err := drainBidiStream(stream, (*pb.EnrichStaffAlternativeNamesRequest).GetStaffIds)
	if err != nil {
		return err
	}
	if len(staffIDs) == 0 {
		return nil
	}

	startTime := time.Now()
	var batch []*pb.StaffAlternativeNamesResult

	if err := csvutil.RunCSVPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "staff_alternative_names",
		InheritEnv: true,
		WriteInput: func(w io.Writer) {
			for _, id := range staffIDs {
				_, _ = fmt.Fprintf(w, "%d\n", id)
			}
		},
		OnStderr: func(line string) {
			_ = stream.Send(&pb.EnrichStaffAlternativeNamesResponse{
				Payload: &pb.EnrichStaffAlternativeNamesResponse_Progress{
					Progress: &pb.ProgressUpdate{
						Phase:       "enriching_staff",
						Message:     line,
						ElapsedSecs: time.Since(startTime).Seconds(),
					},
				},
			})
		},
	}, func(record []string, _ map[string]int) {
		if len(record) < 2 {
			return
		}
		staffID, _ := strconv.Atoi(record[0])
		var altNames []string
		if record[1] != "" {
			altNames = strings.Split(record[1], "|")
		}
		batch = append(batch, &pb.StaffAlternativeNamesResult{
			StaffId:          int32(staffID),
			AlternativeNames: altNames,
		})
		if len(batch) >= 100 {
			_ = stream.Send(&pb.EnrichStaffAlternativeNamesResponse{
				Payload: &pb.EnrichStaffAlternativeNamesResponse_Results{
					Results: &pb.StaffAlternativeNamesBatch{Entries: batch},
				},
			})
			batch = nil
		}
	}); err != nil {
		return err
	}

	if len(batch) > 0 {
		_ = stream.Send(&pb.EnrichStaffAlternativeNamesResponse{
			Payload: &pb.EnrichStaffAlternativeNamesResponse_Results{
				Results: &pb.StaffAlternativeNamesBatch{Entries: batch},
			},
		})
	}
	return nil
}

// EnrichWikidataStudios resolves studios to Wikidata entities.
func (s *Service) EnrichWikidataStudios(
	ctx context.Context,
	stream *connect.BidiStream[pb.EnrichWikidataStudiosRequest, pb.EnrichWikidataStudiosResponse],
) error {
	entries, err := drainBidiStream(stream, (*pb.EnrichWikidataStudiosRequest).GetEntries)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}

	startTime := time.Now()
	var batch []*pb.WikidataStudioResult

	if err := csvutil.RunCSVPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "wikidata_studios",
		InheritEnv: true,
		WriteInput: func(w io.Writer) {
			for _, e := range entries {
				_, _ = fmt.Fprintf(w, "%d,%s\n", e.StudioId, csvutil.EscapeField(e.Name))
			}
		},
		OnStderr: func(line string) {
			_ = stream.Send(&pb.EnrichWikidataStudiosResponse{
				Payload: &pb.EnrichWikidataStudiosResponse_Progress{
					Progress: &pb.ProgressUpdate{
						Phase:       "enriching_studios",
						Message:     line,
						ElapsedSecs: time.Since(startTime).Seconds(),
					},
				},
			})
		},
	}, func(record []string, colIdx map[string]int) {
		batch = append(batch, &pb.WikidataStudioResult{
			StudioId:         csvutil.GetInt32(record, colIdx, "studio_id"),
			WikidataQid:      csvutil.GetStr(record, colIdx, "wikidata_qid"),
			Method:           csvutil.GetStr(record, colIdx, "method"),
			WikipediaEn:      csvutil.GetStr(record, colIdx, "wikipedia_en"),
			WikipediaJa:      csvutil.GetStr(record, colIdx, "wikipedia_ja"),
			WebsiteUrl:       csvutil.GetStr(record, colIdx, "website_url"),
			TwitterHandle:    csvutil.GetStr(record, colIdx, "twitter_handle"),
			YoutubeChannelId: csvutil.GetStr(record, colIdx, "youtube_channel_id"),
		})
		if len(batch) >= 50 {
			_ = stream.Send(&pb.EnrichWikidataStudiosResponse{
				Payload: &pb.EnrichWikidataStudiosResponse_Results{
					Results: &pb.WikidataStudioResultBatch{Entries: batch},
				},
			})
			batch = nil
		}
	}); err != nil {
		return err
	}

	if len(batch) > 0 {
		_ = stream.Send(&pb.EnrichWikidataStudiosResponse{
			Payload: &pb.EnrichWikidataStudiosResponse_Results{
				Results: &pb.WikidataStudioResultBatch{Entries: batch},
			},
		})
	}
	return nil
}

// ScrapeWikipediaStudioContent extracts Wikipedia content for studios.
func (s *Service) ScrapeWikipediaStudioContent(
	ctx context.Context,
	stream *connect.BidiStream[pb.ScrapeWikipediaStudioContentRequest, pb.ScrapeWikipediaStudioContentResponse],
) error {
	entries, err := drainBidiStream(stream, (*pb.ScrapeWikipediaStudioContentRequest).GetEntries)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}

	startTime := time.Now()
	var batch []*pb.WikipediaStudioContentResult

	if err := csvutil.RunCSVPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "wikipedia_studio_content",
		InheritEnv: true,
		WriteInput: func(w io.Writer) {
			_, _ = fmt.Fprintln(w, "studio_id,wikipedia_en")
			for _, e := range entries {
				_, _ = fmt.Fprintf(w, "%d,%s\n", e.StudioId, csvutil.EscapeField(e.WikipediaEn))
			}
		},
		OnStderr: func(line string) {
			_ = stream.Send(&pb.ScrapeWikipediaStudioContentResponse{
				Payload: &pb.ScrapeWikipediaStudioContentResponse_Progress{
					Progress: &pb.ProgressUpdate{
						Phase:       "scraping_studio_wikipedia",
						Message:     line,
						ElapsedSecs: time.Since(startTime).Seconds(),
					},
				},
			})
		},
	}, func(record []string, colIdx map[string]int) {
		batch = append(batch, &pb.WikipediaStudioContentResult{
			StudioId:     csvutil.GetInt32(record, colIdx, "studio_id"),
			WikipediaUrl: csvutil.GetStr(record, colIdx, "wikipedia_url"),
			ContentHtml:  csvutil.GetStr(record, colIdx, "content_html"),
		})
		if len(batch) >= 50 {
			_ = stream.Send(&pb.ScrapeWikipediaStudioContentResponse{
				Payload: &pb.ScrapeWikipediaStudioContentResponse_Results{
					Results: &pb.WikipediaStudioContentBatch{Entries: batch},
				},
			})
			batch = nil
		}
	}); err != nil {
		return err
	}

	if len(batch) > 0 {
		_ = stream.Send(&pb.ScrapeWikipediaStudioContentResponse{
			Payload: &pb.ScrapeWikipediaStudioContentResponse_Results{
				Results: &pb.WikipediaStudioContentBatch{Entries: batch},
			},
		})
	}
	return nil
}

// ─── Direct (non-Connect) Methods ──────────────────────────────────
// Used by the admin pipeline handler to call binaries without gRPC overhead.

// RunWikipediaProduction runs the wikipedia_production binary directly.
// Calls onResult for each scraped result.
func (s *Service) RunWikipediaProduction(
	ctx context.Context,
	entries []struct {
		AnilistID   int32
		WikipediaEn string
	},
	onResult func(anilistID int32, html string),
) error {
	if len(entries) == 0 {
		return nil
	}

	return csvutil.RunCSVPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "wikipedia_production",
		InheritEnv: true,
		WriteInput: func(w io.Writer) {
			_, _ = fmt.Fprintln(w, "anilist_id,wikipedia_en")
			for _, e := range entries {
				_, _ = fmt.Fprintf(w, "%d,%s\n", e.AnilistID, csvutil.EscapeField(e.WikipediaEn))
			}
		},
		OnStderr: func(line string) { logger.Info("wikipedia production progress", "line", line) },
	}, func(record []string, colIdx map[string]int) {
		anilistID := csvutil.GetInt32(record, colIdx, "anilist_id")
		html := csvutil.GetStr(record, colIdx, "production_html")
		if anilistID > 0 && html != "" {
			onResult(anilistID, html)
		}
	})
}

// MalIDMapping holds a single AniList→MAL ID mapping.
type MalIDMapping struct {
	AnilistID int32
	MalID     int32
}

// RunBackfillMalIds runs the backfill_mal_ids binary directly.
func (s *Service) RunBackfillMalIds(ctx context.Context, anilistIDs []int32) ([]MalIDMapping, error) {
	if len(anilistIDs) == 0 {
		return nil, nil
	}

	var mappings []MalIDMapping

	if err := csvutil.RunCSVPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "backfill_mal_ids",
		WriteInput: func(w io.Writer) {
			for _, id := range anilistIDs {
				_, _ = fmt.Fprintf(w, "%d\n", id)
			}
		},
	}, func(record []string, _ map[string]int) {
		if len(record) < 2 {
			return
		}
		anilistID, _ := strconv.Atoi(record[0])
		malID, _ := strconv.Atoi(record[1])
		mappings = append(mappings, MalIDMapping{
			AnilistID: int32(anilistID),
			MalID:     int32(malID),
		})
	}); err != nil {
		return nil, err
	}

	return mappings, nil
}

// WikidataEntry holds input for direct wikidata enrichment.
type WikidataEntry struct {
	AnilistID    int32
	MalID        int32
	TitleEnglish string
	TitleRomaji  string
	SeasonYear   int32
	Type         string
	Format       string
}

// WikidataResultDirect holds a single wikidata result for direct callers.
type WikidataResultDirect struct {
	AnilistID                                                                                          int32
	WikidataQID, Method, WikipediaEn, WikipediaJa                                                      string
	LivechartID, NotifyID, TvdbID, TmdbMovieID, TmdbTvID, TvmazeID, MywaifulistID, UnconsentingMediaID string
	MalID                                                                                              int32
	AnnID, AnimeplanetSlug                                                                             string
}

func parseWikidataResultDirect(record []string, colIdx map[string]int) WikidataResultDirect {
	return WikidataResultDirect{
		AnilistID:           csvutil.GetInt32(record, colIdx, "anilist_id"),
		WikidataQID:         csvutil.GetStr(record, colIdx, "wikidata_qid"),
		Method:              csvutil.GetStr(record, colIdx, "method"),
		WikipediaEn:         csvutil.GetStr(record, colIdx, "wikipedia_en"),
		WikipediaJa:         csvutil.GetStr(record, colIdx, "wikipedia_ja"),
		LivechartID:         csvutil.GetStr(record, colIdx, "livechart_id"),
		NotifyID:            csvutil.GetStr(record, colIdx, "notify_id"),
		TvdbID:              csvutil.GetStr(record, colIdx, "tvdb_id"),
		TmdbMovieID:         csvutil.GetStr(record, colIdx, "tmdb_movie_id"),
		TmdbTvID:            csvutil.GetStr(record, colIdx, "tmdb_tv_id"),
		TvmazeID:            csvutil.GetStr(record, colIdx, "tvmaze_id"),
		MywaifulistID:       csvutil.GetStr(record, colIdx, "mywaifulist_id"),
		UnconsentingMediaID: csvutil.GetStr(record, colIdx, "unconsenting_media_id"),
		MalID:               csvutil.GetInt32(record, colIdx, "mal_id"),
		AnnID:               csvutil.GetStr(record, colIdx, "ann_id"),
		AnimeplanetSlug:     csvutil.GetStr(record, colIdx, "animeplanet_slug"),
	}
}

// RunEnrichWikidata runs the wikidata_qid binary directly.
func (s *Service) RunEnrichWikidata(
	ctx context.Context,
	entries []WikidataEntry,
	onResult func(WikidataResultDirect),
) error {
	if len(entries) == 0 {
		return nil
	}

	return csvutil.RunCSVPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "wikidata_qid",
		Args:       []string{"-sparql-workers=100", "-stream", "-per-proxy-ua"},
		InheritEnv: true,
		WriteInput: func(w io.Writer) {
			for _, e := range entries {
				_, _ = fmt.Fprintf(w, "%d,%d,%s,%s,%d,%s,%s\n",
					e.AnilistID, e.MalID,
					csvutil.EscapeField(e.TitleEnglish), csvutil.EscapeField(e.TitleRomaji),
					e.SeasonYear, e.Type, e.Format)
			}
		},
		OnStderr: func(line string) { logger.Info("enrich wikidata progress", "line", line) },
	}, func(record []string, colIdx map[string]int) {
		onResult(parseWikidataResultDirect(record, colIdx))
	})
}

// WikidataPropsEntry holds input for direct wikidata props backfill.
type WikidataPropsEntry struct {
	AnilistID   int32
	WikidataQID string
}

// RunBackfillWikidataProps runs the wikidata_backfill_props binary directly.
func (s *Service) RunBackfillWikidataProps(
	ctx context.Context,
	entries []WikidataPropsEntry,
	onResult func(WikidataResultDirect),
) error {
	if len(entries) == 0 {
		return nil
	}

	return csvutil.RunCSVPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "wikidata_backfill_props",
		Args:       []string{"-sparql-workers=100"},
		InheritEnv: true,
		WriteInput: func(w io.Writer) {
			for _, e := range entries {
				_, _ = fmt.Fprintf(w, "%d,%s\n", e.AnilistID, e.WikidataQID)
			}
		},
		OnStderr: func(line string) { logger.Info("backfill wikidata props progress", "line", line) },
	}, func(record []string, colIdx map[string]int) {
		onResult(parseWikidataResultDirect(record, colIdx))
	})
}

// StaffAltNameResult holds a single staff alternative names result.
type StaffAltNameResult struct {
	StaffID          int32
	AlternativeNames []string
}

// RunEnrichStaffAlternativeNames runs the staff_alternative_names binary directly.
func (s *Service) RunEnrichStaffAlternativeNames(
	ctx context.Context,
	staffIDs []int32,
	onResult func(StaffAltNameResult),
) error {
	if len(staffIDs) == 0 {
		return nil
	}

	return csvutil.RunCSVPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "staff_alternative_names",
		InheritEnv: true,
		WriteInput: func(w io.Writer) {
			for _, id := range staffIDs {
				_, _ = fmt.Fprintf(w, "%d\n", id)
			}
		},
		OnStderr: func(line string) { logger.Info("enrich staff alt names progress", "line", line) },
	}, func(record []string, _ map[string]int) {
		if len(record) < 2 {
			return
		}
		staffID, _ := strconv.Atoi(record[0])
		var altNames []string
		if record[1] != "" {
			altNames = strings.Split(record[1], "|")
		}
		onResult(StaffAltNameResult{
			StaffID:          int32(staffID),
			AlternativeNames: altNames,
		})
	})
}

// WikidataStudioEntry holds input for direct studio wikidata enrichment.
type WikidataStudioEntry struct {
	StudioID int32
	Name     string
}

// WikidataStudioResultDirect holds a single studio wikidata result.
type WikidataStudioResultDirect struct {
	StudioID         int32
	WikidataQID      string
	Method           string
	WikipediaEn      string
	WikipediaJa      string
	WebsiteURL       string
	TwitterHandle    string
	YoutubeChannelID string
}

// RunEnrichWikidataStudios runs the wikidata_studios binary directly.
func (s *Service) RunEnrichWikidataStudios(
	ctx context.Context,
	entries []WikidataStudioEntry,
	onResult func(WikidataStudioResultDirect),
) error {
	if len(entries) == 0 {
		return nil
	}

	return csvutil.RunCSVPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "wikidata_studios",
		InheritEnv: true,
		WriteInput: func(w io.Writer) {
			for _, e := range entries {
				_, _ = fmt.Fprintf(w, "%d,%s\n", e.StudioID, csvutil.EscapeField(e.Name))
			}
		},
		OnStderr: func(line string) { logger.Info("enrich wikidata studios progress", "line", line) },
	}, func(record []string, colIdx map[string]int) {
		onResult(WikidataStudioResultDirect{
			StudioID:         csvutil.GetInt32(record, colIdx, "studio_id"),
			WikidataQID:      csvutil.GetStr(record, colIdx, "wikidata_qid"),
			Method:           csvutil.GetStr(record, colIdx, "method"),
			WikipediaEn:      csvutil.GetStr(record, colIdx, "wikipedia_en"),
			WikipediaJa:      csvutil.GetStr(record, colIdx, "wikipedia_ja"),
			WebsiteURL:       csvutil.GetStr(record, colIdx, "website_url"),
			TwitterHandle:    csvutil.GetStr(record, colIdx, "twitter_handle"),
			YoutubeChannelID: csvutil.GetStr(record, colIdx, "youtube_channel_id"),
		})
	})
}

// WikipediaStudioEntry holds input for direct studio Wikipedia scraping.
type WikipediaStudioEntry struct {
	StudioID    int32
	WikipediaEn string
}

// WikipediaStudioContentResult holds a single studio Wikipedia content result.
type WikipediaStudioContentResult struct {
	StudioID    int32
	ContentHTML string
}

// RunScrapeWikipediaStudioContent runs the wikipedia_studio_content binary directly.
func (s *Service) RunScrapeWikipediaStudioContent(
	ctx context.Context,
	entries []WikipediaStudioEntry,
	onResult func(WikipediaStudioContentResult),
) error {
	if len(entries) == 0 {
		return nil
	}

	return csvutil.RunCSVPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "wikipedia_studio_content",
		InheritEnv: true,
		WriteInput: func(w io.Writer) {
			_, _ = fmt.Fprintln(w, "studio_id,wikipedia_en")
			for _, e := range entries {
				_, _ = fmt.Fprintf(w, "%d,%s\n", e.StudioID, csvutil.EscapeField(e.WikipediaEn))
			}
		},
		OnStderr: func(line string) { logger.Info("wikipedia studio content progress", "line", line) },
	}, func(record []string, colIdx map[string]int) {
		studioID := csvutil.GetInt32(record, colIdx, "studio_id")
		html := csvutil.GetStr(record, colIdx, "content_html")
		if studioID > 0 && html != "" {
			onResult(WikipediaStudioContentResult{
				StudioID:    studioID,
				ContentHTML: html,
			})
		}
	})
}
