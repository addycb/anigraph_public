package recommendations

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"time"

	"connectrpc.com/connect"

	pb "anigraph/backend/gen/anigraph/v1"
	"anigraph/backend/internal/csvutil"
	"anigraph/backend/internal/logging"
)

var logger = logging.Component("recommendations_service")

// Service implements the RecommendationService ConnectRPC handler.
type Service struct{}

func NewService() *Service {
	return &Service{}
}

func (s *Service) ComputeRecommendations(
	ctx context.Context,
	req *connect.Request[pb.ComputeRecommendationsRequest],
	stream *connect.ServerStream[pb.ComputeRecommendationsResponse],
) error {
	dataDir := req.Msg.GetDataDir()
	outputDir := req.Msg.GetOutputDir()
	if outputDir == "" {
		outputDir = dataDir
	}
	incremental := req.Msg.GetIncremental()
	workers := req.Msg.GetWorkers()

	startTime := time.Now()

	if err := stream.Send(&pb.ComputeRecommendationsResponse{
		Payload: &pb.ComputeRecommendationsResponse_Progress{
			Progress: &pb.ProgressUpdate{
				Phase:   "starting",
				Message: fmt.Sprintf("Computing recommendations (incremental=%v)", incremental),
			},
		},
	}); err != nil {
		return err
	}

	// Build args.
	args := []string{
		fmt.Sprintf("-dir=%s", dataDir),
		fmt.Sprintf("-output=%s", outputDir),
	}
	if incremental {
		args = append(args, "-incremental")
	}
	if workers > 0 {
		args = append(args, fmt.Sprintf("-workers=%d", workers))
	}

	if err := csvutil.RunPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "compute_recommendations",
		Args:       args,
	}, func(stdout io.Reader) error {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if err := stream.Send(&pb.ComputeRecommendationsResponse{
				Payload: &pb.ComputeRecommendationsResponse_Progress{
					Progress: &pb.ProgressUpdate{
						Phase:       "computing",
						Message:     scanner.Text(),
						ElapsedSecs: time.Since(startTime).Seconds(),
					},
				},
			}); err != nil {
				logger.Warn("stream send failed", "error", err)
			}
		}
		return nil
	}); err != nil {
		return connect.NewError(connect.CodeInternal, err)
	}

	duration := time.Since(startTime)
	return stream.Send(&pb.ComputeRecommendationsResponse{
		Payload: &pb.ComputeRecommendationsResponse_Complete{
			Complete: &pb.RecommendationsComplete{
				DurationSecs: duration.Seconds(),
				BinaryPath:   fmt.Sprintf("%s/recommendations.bin", outputDir),
				CsvPath:      fmt.Sprintf("%s/recommendations.csv", outputDir),
			},
		},
	})
}

// RunComputeRecommendations runs the compute_recommendations binary directly.
func (s *Service) RunComputeRecommendations(ctx context.Context, dataDir, outputDir string, incremental bool, workers int32, onProgress func(string)) error {
	if outputDir == "" {
		outputDir = dataDir
	}

	args := []string{
		fmt.Sprintf("-dir=%s", dataDir),
		fmt.Sprintf("-output=%s", outputDir),
	}
	if incremental {
		args = append(args, "-incremental")
	}
	if workers > 0 {
		args = append(args, fmt.Sprintf("-workers=%d", workers))
	}

	return csvutil.RunPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "compute_recommendations",
		Args:       args,
	}, func(stdout io.Reader) error {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if onProgress != nil {
				onProgress(scanner.Text())
			}
		}
		return nil
	})
}
