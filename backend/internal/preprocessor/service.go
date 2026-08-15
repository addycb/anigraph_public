package preprocessor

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

var logger = logging.Component("preprocessor_service")

// Service implements the PreprocessorService ConnectRPC handler.
type Service struct{}

func NewService() *Service {
	return &Service{}
}

func (s *Service) PreprocessData(
	ctx context.Context,
	req *connect.Request[pb.PreprocessDataRequest],
	stream *connect.ServerStream[pb.PreprocessDataResponse],
) error {
	dataDir := req.Msg.GetDataDir()
	if dataDir == "" {
		return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("data_dir is required"))
	}

	startTime := time.Now()

	if err := stream.Send(&pb.PreprocessDataResponse{
		Payload: &pb.PreprocessDataResponse_Progress{
			Progress: &pb.ProgressUpdate{
				Phase:   "starting",
				Message: fmt.Sprintf("Preprocessing CSVs in %s", dataDir),
			},
		},
	}); err != nil {
		return err
	}

	if err := csvutil.RunPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "preprocess_csv",
		Args:       []string{fmt.Sprintf("-dir=%s", dataDir)},
	}, func(stdout io.Reader) error {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if err := stream.Send(&pb.PreprocessDataResponse{
				Payload: &pb.PreprocessDataResponse_Progress{
					Progress: &pb.ProgressUpdate{
						Phase:       "preprocessing",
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
	return stream.Send(&pb.PreprocessDataResponse{
		Payload: &pb.PreprocessDataResponse_Complete{
			Complete: &pb.PreprocessComplete{
				DurationSecs: duration.Seconds(),
			},
		},
	})
}

// RunPreprocessData runs the preprocess_csv binary directly, bypassing Connect.
// Calls onProgress for each stdout line.
func (s *Service) RunPreprocessData(ctx context.Context, dataDir string, onProgress func(string)) error {
	if dataDir == "" {
		return fmt.Errorf("data_dir is required")
	}

	return csvutil.RunPipeline(ctx, csvutil.PipelineConfig{
		BinaryName: "preprocess_csv",
		Args:       []string{fmt.Sprintf("-dir=%s", dataDir)},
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
