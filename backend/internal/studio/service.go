package studio

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"connectrpc.com/connect"

	pb "anigraph/backend/gen/anigraph/v1"
	"anigraph/backend/internal/csvutil"
	"anigraph/backend/internal/logging"
)

var logger = logging.Component("studio_service")

// Service implements the StudioService ConnectRPC handler.
type Service struct{}

func NewService() *Service {
	return &Service{}
}

func (s *Service) FetchStudioImages(
	ctx context.Context,
	req *connect.Request[pb.FetchStudioImagesRequest],
	stream *connect.ServerStream[pb.FetchStudioImagesResponse],
) error {
	startTime := time.Now()
	studios := req.Msg.GetStudios()

	if len(studios) == 0 {
		return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("no studios provided"))
	}

	tmpDir, err := os.MkdirTemp("", "studio-images-*")
	if err != nil {
		return connect.NewError(connect.CodeInternal, fmt.Errorf("temp dir: %w", err))
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Write input CSV.
	inputPath := filepath.Join(tmpDir, "input.csv")
	if err := writeStudioInputCSV(inputPath, studios); err != nil {
		return connect.NewError(connect.CodeInternal, err)
	}

	outputPath := filepath.Join(tmpDir, "output.csv")

	if err := csvutil.RunPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "fetch_studio_images",
		Args: []string{
			fmt.Sprintf("-input=%s", inputPath),
			fmt.Sprintf("-output=%s", outputPath),
		},
		OnStderr: func(line string) {
			_ = stream.Send(&pb.FetchStudioImagesResponse{
				Payload: &pb.FetchStudioImagesResponse_Progress{
					Progress: &pb.ProgressUpdate{
						Phase:       "fetching_images",
						Message:     line,
						ElapsedSecs: time.Since(startTime).Seconds(),
					},
				},
			})
		},
	}, nil); err != nil {
		return connect.NewError(connect.CodeInternal, err)
	}

	// Read output CSV.
	results, err := readStudioResults(outputPath)
	if err != nil {
		return connect.NewError(connect.CodeInternal, fmt.Errorf("read output: %w", err))
	}

	if err := stream.Send(&pb.FetchStudioImagesResponse{
		Payload: &pb.FetchStudioImagesResponse_Results{
			Results: &pb.StudioImageBatch{Entries: results},
		},
	}); err != nil {
		return err
	}

	fetched, failed := 0, 0
	for _, r := range results {
		if r.ImageUrl != "" {
			fetched++
		} else {
			failed++
		}
	}

	return stream.Send(&pb.FetchStudioImagesResponse{
		Payload: &pb.FetchStudioImagesResponse_Complete{
			Complete: &pb.FetchStudioImagesComplete{
				Total:        int32(len(studios)),
				Fetched:      int32(fetched),
				Failed:       int32(failed),
				DurationSecs: time.Since(startTime).Seconds(),
			},
		},
	})
}

// StudioImageInput holds input for direct studio image fetching.
type StudioImageInput struct {
	StudioName  string
	MalAnimeIDs []int32
}

// StudioImageResultDirect holds a single studio image result.
type StudioImageResultDirect struct {
	StudioName  string
	MalID       int32
	ImageURL    string
	Description string
}

// RunFetchStudioImages runs the fetch_studio_images binary directly.
func (s *Service) RunFetchStudioImages(ctx context.Context, studios []StudioImageInput, onResult func(StudioImageResultDirect)) error {
	if len(studios) == 0 {
		return nil
	}

	tmpDir, err := os.MkdirTemp("", "studio-images-*")
	if err != nil {
		return fmt.Errorf("temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	inputPath := filepath.Join(tmpDir, "input.csv")
	if err := writeStudioInputCSVDirect(inputPath, studios); err != nil {
		return err
	}

	outputPath := filepath.Join(tmpDir, "output.csv")

	if err := csvutil.RunPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "fetch_studio_images",
		Args: []string{
			fmt.Sprintf("-input=%s", inputPath),
			fmt.Sprintf("-output=%s", outputPath),
		},
		OnStderr: func(line string) { logger.Info("fetch studio images progress", "line", line) },
	}, nil); err != nil {
		return err
	}

	results, err := readStudioResults(outputPath)
	if err != nil {
		return fmt.Errorf("read output: %w", err)
	}

	for _, r := range results {
		onResult(StudioImageResultDirect{
			StudioName:  r.StudioName,
			MalID:       r.MalId,
			ImageURL:    r.ImageUrl,
			Description: r.Description,
		})
	}

	return nil
}

// writeStudioInputCSV writes studio input for the proto-based handler.
func writeStudioInputCSV(path string, studios []*pb.StudioImageInput) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create input CSV: %w", err)
	}
	w := csv.NewWriter(f)
	_ = w.Write([]string{"studio_name", "mal_anime_id_1", "mal_anime_id_2", "mal_anime_id_3"})
	for _, studio := range studios {
		row := []string{studio.StudioName}
		for i := 0; i < 3; i++ {
			if i < len(studio.MalAnimeIds) {
				row = append(row, fmt.Sprintf("%d", studio.MalAnimeIds[i]))
			} else {
				row = append(row, "")
			}
		}
		_ = w.Write(row)
	}
	w.Flush()
	_ = f.Close()
	return w.Error()
}

// writeStudioInputCSVDirect writes studio input for the direct caller.
func writeStudioInputCSVDirect(path string, studios []StudioImageInput) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create input CSV: %w", err)
	}
	w := csv.NewWriter(f)
	_ = w.Write([]string{"studio_name", "mal_anime_id_1", "mal_anime_id_2", "mal_anime_id_3"})
	for _, studio := range studios {
		row := []string{studio.StudioName}
		for i := 0; i < 3; i++ {
			if i < len(studio.MalAnimeIDs) {
				row = append(row, fmt.Sprintf("%d", studio.MalAnimeIDs[i]))
			} else {
				row = append(row, "")
			}
		}
		_ = w.Write(row)
	}
	w.Flush()
	_ = f.Close()
	return w.Error()
}

func readStudioResults(path string) ([]*pb.StudioImageResult, error) {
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

	var results []*pb.StudioImageResult
	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			continue
		}
		results = append(results, &pb.StudioImageResult{
			StudioName:  csvutil.GetStr(record, colIdx, "studio_name"),
			MalId:       csvutil.GetInt32(record, colIdx, "mal_id"),
			ImageUrl:    csvutil.GetStr(record, colIdx, "image_url"),
			Description: csvutil.GetStr(record, colIdx, "description"),
		})
	}
	return results, nil
}
