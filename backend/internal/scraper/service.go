package scraper

import (
	"bufio"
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

var logger = logging.Component("scraper_service")

// Service implements the ScraperService ConnectRPC handler.
type Service struct{}

func NewService() *Service {
	return &Service{}
}

func (s *Service) ScrapeIncremental(
	ctx context.Context,
	req *connect.Request[pb.ScrapeIncrementalRequest],
	stream *connect.ServerStream[pb.ScrapeIncrementalResponse],
) error {
	maxID := req.Msg.GetMaxId()
	startTime := time.Now()

	// Write directly to the caller's output directory if provided,
	// otherwise use a temp directory.
	outputDir := req.Msg.GetOutputDir()
	if outputDir == "" {
		var err error
		outputDir, err = os.MkdirTemp("", "scrape-*")
		if err != nil {
			return connect.NewError(connect.CodeInternal, fmt.Errorf("create temp dir: %w", err))
		}
		defer func() { _ = os.RemoveAll(outputDir) }()
	} else {
		_ = os.MkdirAll(outputDir, 0o755)
	}

	// Send initial progress.
	if err := stream.Send(&pb.ScrapeIncrementalResponse{
		Payload: &pb.ScrapeIncrementalResponse_Progress{
			Progress: &pb.ProgressUpdate{
				Phase:   "starting",
				Message: fmt.Sprintf("Starting incremental scrape from max_id=%d", maxID),
			},
		},
	}); err != nil {
		return err
	}

	// Run the scraper binary.
	if err := csvutil.RunPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "scrape_incremental",
		Args: []string{
			fmt.Sprintf("--max-id=%d", maxID),
			fmt.Sprintf("--output-dir=%s", outputDir),
		},
		InheritEnv: true,
		OnStderr: func(line string) {
			if err := stream.Send(&pb.ScrapeIncrementalResponse{
				Payload: &pb.ScrapeIncrementalResponse_Progress{
					Progress: &pb.ProgressUpdate{
						Phase:       "scraping",
						Message:     line,
						ElapsedSecs: time.Since(startTime).Seconds(),
					},
				},
			}); err != nil {
				logger.Warn("stream send failed", "error", err)
			}
		},
	}, nil); err != nil {
		return connect.NewError(connect.CodeInternal, err)
	}

	// Read output CSV files and stream as batches.
	batch := &pb.ScrapeBatch{}

	// Read media delta.
	mediaCount, err := readMediaCSV(filepath.Join(outputDir, "media_delta.csv"), batch)
	if err != nil {
		logger.Warn("media CSV read failed", "path", filepath.Join(outputDir, "media_delta.csv"), "error", err)
	}

	// Read staff delta.
	staffCount, err := readStaffCSV(filepath.Join(outputDir, "staff_delta.csv"), batch)
	if err != nil {
		logger.Warn("staff CSV read failed", "path", filepath.Join(outputDir, "staff_delta.csv"), "error", err)
	}

	// Read edges delta.
	edgeCount, err := readEdgesCSV(filepath.Join(outputDir, "media_staff_edges_delta.csv"), batch)
	if err != nil {
		logger.Warn("edges CSV read failed", "path", filepath.Join(outputDir, "media_staff_edges_delta.csv"), "error", err)
	}

	// Read relations delta.
	relCount, err := readRelationsCSV(filepath.Join(outputDir, "media_relations_delta.csv"), batch)
	if err != nil {
		logger.Warn("relations CSV read failed", "path", filepath.Join(outputDir, "media_relations_delta.csv"), "error", err)
	}

	// Read changed staff IDs.
	changedStaffIDs, _ := readChangedStaffIDs(filepath.Join(outputDir, "changed_staff_ids.txt"))
	batch.ChangedStaffIds = changedStaffIDs

	// Send the batch.
	if err := stream.Send(&pb.ScrapeIncrementalResponse{
		Payload: &pb.ScrapeIncrementalResponse_Batch{Batch: batch},
	}); err != nil {
		return err
	}

	// Read failed pages.
	failedPages, _ := readFailedPages(filepath.Join(outputDir, "failed_pages.txt"))

	// Send completion.
	duration := time.Since(startTime)
	return stream.Send(&pb.ScrapeIncrementalResponse{
		Payload: &pb.ScrapeIncrementalResponse_Complete{
			Complete: &pb.ScrapeComplete{
				TotalMedia:        int32(mediaCount),
				TotalStaff:        int32(staffCount),
				TotalEdges:        int32(edgeCount),
				TotalRelations:    int32(relCount),
				ChangedStaffCount: int32(len(changedStaffIDs)),
				DurationSecs:      duration.Seconds(),
				FailedPages:       failedPages,
			},
		},
	})
}

// RunScrapeIncremental runs the scrape_incremental binary directly, bypassing Connect.
// outputDir is where the CSVs are written. onProgress is called for each stderr line.
// updatedSince controls the update pass: -1 = skip, 0 = full baseline, >0 = incremental since timestamp.
func (s *Service) RunScrapeIncremental(ctx context.Context, maxID int32, updatedSince int64, outputDir string, onProgress func(string)) error {
	if outputDir == "" {
		var err error
		outputDir, err = os.MkdirTemp("", "scrape-*")
		if err != nil {
			return fmt.Errorf("create temp dir: %w", err)
		}
		defer func() { _ = os.RemoveAll(outputDir) }()
	} else {
		_ = os.MkdirAll(outputDir, 0o755)
	}

	return csvutil.RunPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "scrape_incremental",
		Args: []string{
			fmt.Sprintf("--max-id=%d", maxID),
			fmt.Sprintf("--output-dir=%s", outputDir),
			fmt.Sprintf("--updated-since=%d", updatedSince),
		},
		InheritEnv: true,
		OnStdout: func(line string) {
			if onProgress != nil {
				onProgress(line)
			}
		},
		OnStderr: func(line string) {
			if onProgress != nil {
				onProgress(line)
			}
		},
	}, nil)
}

// readMediaCSV reads media_delta.csv and populates batch.Media.
func readMediaCSV(path string, batch *pb.ScrapeBatch) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()

	reader := csv.NewReader(f)
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true

	header, err := reader.Read()
	if err != nil {
		return 0, err
	}

	colIdx := csvutil.MakeColIndex(header)
	count := 0

	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			continue
		}

		entry := &pb.MediaEntry{
			AnilistId:        csvutil.GetInt32(record, colIdx, "id"),
			Type:             csvutil.GetStr(record, colIdx, "type"),
			Format:           csvutil.GetStr(record, colIdx, "format"),
			Status:           csvutil.GetStr(record, colIdx, "status"),
			TitleRomaji:      csvutil.GetStr(record, colIdx, "title_romaji"),
			TitleEnglish:     csvutil.GetStr(record, colIdx, "title_english"),
			TitleNative:      csvutil.GetStr(record, colIdx, "title_native"),
			Description:      csvutil.GetStr(record, colIdx, "description"),
			Season:           csvutil.GetStr(record, colIdx, "season"),
			SeasonYear:       csvutil.GetInt32(record, colIdx, "seasonYear"),
			Episodes:         csvutil.GetInt32(record, colIdx, "episodes"),
			Duration:         csvutil.GetInt32(record, colIdx, "duration"),
			Chapters:         csvutil.GetInt32(record, colIdx, "chapters"),
			Volumes:          csvutil.GetInt32(record, colIdx, "volumes"),
			CountryOfOrigin:  csvutil.GetStr(record, colIdx, "countryOfOrigin"),
			Source:           csvutil.GetStr(record, colIdx, "source"),
			CoverImageLarge:  csvutil.GetStr(record, colIdx, "coverImage_large"),
			CoverImageMedium: csvutil.GetStr(record, colIdx, "coverImage_medium"),
			CoverImageColor:  csvutil.GetStr(record, colIdx, "coverImage_color"),
			BannerImage:      csvutil.GetStr(record, colIdx, "bannerImage"),
			AverageScore:     csvutil.GetInt32(record, colIdx, "averageScore"),
			MeanScore:        csvutil.GetInt32(record, colIdx, "meanScore"),
			Popularity:       csvutil.GetInt32(record, colIdx, "popularity"),
			Favourites:       csvutil.GetInt32(record, colIdx, "favourites"),
			IsAdult:          csvutil.GetStr(record, colIdx, "isAdult") == "true",
			SiteUrl:          csvutil.GetStr(record, colIdx, "siteUrl"),
			MalId:            csvutil.GetInt32(record, colIdx, "idMal"),
			UpdatedAt:        csvutil.GetInt32(record, colIdx, "updatedAt"),
		}

		// Parse start date.
		if y := csvutil.GetInt32(record, colIdx, "startDate_year"); y > 0 {
			entry.StartDate = &pb.FuzzyDate{
				Year:  y,
				Month: csvutil.GetInt32(record, colIdx, "startDate_month"),
				Day:   csvutil.GetInt32(record, colIdx, "startDate_day"),
			}
		}

		// Parse end date.
		if y := csvutil.GetInt32(record, colIdx, "endDate_year"); y > 0 {
			entry.EndDate = &pb.FuzzyDate{
				Year:  y,
				Month: csvutil.GetInt32(record, colIdx, "endDate_month"),
				Day:   csvutil.GetInt32(record, colIdx, "endDate_day"),
			}
		}

		// Parse genres (pipe-delimited).
		if g := csvutil.GetStr(record, colIdx, "genres"); g != "" {
			entry.Genres = strings.Split(g, "|")
		}

		// Parse synonyms (pipe-delimited).
		if syn := csvutil.GetStr(record, colIdx, "synonyms"); syn != "" {
			entry.Synonyms = strings.Split(syn, "|")
		}

		batch.Media = append(batch.Media, entry)
		count++
	}

	return count, nil
}

// readStaffCSV reads staff_delta.csv and populates batch.Staff.
func readStaffCSV(path string, batch *pb.ScrapeBatch) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()

	reader := csv.NewReader(f)
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true

	header, err := reader.Read()
	if err != nil {
		return 0, err
	}

	colIdx := csvutil.MakeColIndex(header)
	count := 0

	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			continue
		}

		entry := &pb.StaffEntry{
			StaffId:     csvutil.GetInt32(record, colIdx, "id"),
			NameFull:    csvutil.GetStr(record, colIdx, "name_full"),
			NameNative:  csvutil.GetStr(record, colIdx, "name_native"),
			NameFirst:   csvutil.GetStr(record, colIdx, "name_first"),
			NameMiddle:  csvutil.GetStr(record, colIdx, "name_middle"),
			NameLast:    csvutil.GetStr(record, colIdx, "name_last"),
			ImageLarge:  csvutil.GetStr(record, colIdx, "image_large"),
			Description: csvutil.GetStr(record, colIdx, "description"),
			Gender:      csvutil.GetStr(record, colIdx, "gender"),
			HomeTown:    csvutil.GetStr(record, colIdx, "homeTown"),
			SiteUrl:     csvutil.GetStr(record, colIdx, "siteUrl"),
			Favourites:  csvutil.GetInt32(record, colIdx, "favourites"),
		}

		batch.Staff = append(batch.Staff, entry)
		count++
	}

	return count, nil
}

// readEdgesCSV reads media_staff_edges_delta.csv and populates batch.Edges.
func readEdgesCSV(path string, batch *pb.ScrapeBatch) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()

	reader := csv.NewReader(f)
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true

	header, err := reader.Read()
	if err != nil {
		return 0, err
	}

	colIdx := csvutil.MakeColIndex(header)
	count := 0

	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			continue
		}

		batch.Edges = append(batch.Edges, &pb.MediaStaffEdge{
			MediaId: csvutil.GetInt32(record, colIdx, "mediaId"),
			StaffId: csvutil.GetInt32(record, colIdx, "staffId"),
			Role:    csvutil.GetStr(record, colIdx, "role"),
		})
		count++
	}

	return count, nil
}

// readRelationsCSV reads media_relations_delta.csv and populates batch.Relations.
func readRelationsCSV(path string, batch *pb.ScrapeBatch) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()

	reader := csv.NewReader(f)
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true

	header, err := reader.Read()
	if err != nil {
		return 0, err
	}

	colIdx := csvutil.MakeColIndex(header)
	count := 0

	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			continue
		}

		batch.Relations = append(batch.Relations, &pb.MediaRelation{
			SourceId:     csvutil.GetInt32(record, colIdx, "sourceId"),
			TargetId:     csvutil.GetInt32(record, colIdx, "targetId"),
			RelationType: csvutil.GetStr(record, colIdx, "relationType"),
		})
		count++
	}

	return count, nil
}

// readChangedStaffIDs reads changed_staff_ids.txt (one ID per line).
func readChangedStaffIDs(path string) ([]int32, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var ids []int32
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if id, err := strconv.Atoi(line); err == nil {
			ids = append(ids, int32(id))
		}
	}
	return ids, nil
}

// readFailedPages reads failed_pages.txt.
func readFailedPages(path string) ([]int32, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var pages []int32
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if p, err := strconv.Atoi(line); err == nil {
			pages = append(pages, int32(p))
		}
	}
	return pages, nil
}
