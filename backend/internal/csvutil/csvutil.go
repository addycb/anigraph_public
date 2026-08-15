package csvutil

import (
	"bufio"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// FindBinary locates a Go binary in common locations.
func FindBinary(name string) string {
	candidates := []string{
		"/app/backend/" + name,
		"./" + name,
	}
	for _, c := range candidates {
		if _, err := exec.LookPath(c); err == nil {
			return c
		}
	}
	return name
}

// MakeColIndex builds a column-name to index mapping from a CSV header row.
func MakeColIndex(header []string) map[string]int {
	m := make(map[string]int, len(header))
	for i, h := range header {
		m[h] = i
	}
	return m
}

// GetStr extracts a string value from a CSV record by column name.
func GetStr(record []string, colIdx map[string]int, col string) string {
	if idx, ok := colIdx[col]; ok && idx < len(record) {
		return record[idx]
	}
	return ""
}

// GetInt32 extracts an int32 value from a CSV record by column name.
func GetInt32(record []string, colIdx map[string]int, col string) int32 {
	s := GetStr(record, colIdx, col)
	if s == "" {
		return 0
	}
	v, _ := strconv.Atoi(s)
	return int32(v)
}

// EscapeField escapes a string for inclusion in a hand-written CSV line.
func EscapeField(s string) string {
	if strings.ContainsAny(s, ",\"\n") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

// PipelineConfig describes how to run a binary that communicates via stdin/stdout/stderr.
type PipelineConfig struct {
	BinaryName string            // resolved via FindBinary
	Args       []string          // command-line arguments
	InheritEnv bool              // if true, passes os.Environ() to the command
	WriteInput func(w io.Writer) // called in a goroutine to feed stdin; nil = close stdin immediately
	OnStdout   func(line string) // called for each stdout line; nil = no line-by-line capture (stdout may still be consumed by processStdout)
	OnStderr   func(line string) // called for each stderr line; nil = discard
}

// RunPipeline starts a binary and wires up stdin/stdout/stderr per cfg.
// processStdout is called with the binary's stdout; pass nil to discard stdout.
func RunPipeline(ctx context.Context, cfg PipelineConfig, processStdout func(io.Reader) error) error {
	binaryPath := FindBinary(cfg.BinaryName)
	cmd := exec.CommandContext(ctx, binaryPath, cfg.Args...)
	if cfg.InheritEnv {
		cmd.Env = os.Environ()
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("stdin pipe: %w", err)
	}

	var stdout io.ReadCloser
	if processStdout != nil || cfg.OnStdout != nil {
		stdout, err = cmd.StdoutPipe()
		if err != nil {
			return fmt.Errorf("stdout pipe: %w", err)
		}
	}

	var stderrPipe io.ReadCloser
	if cfg.OnStderr != nil {
		stderrPipe, err = cmd.StderrPipe()
		if err != nil {
			return fmt.Errorf("stderr pipe: %w", err)
		}
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", cfg.BinaryName, err)
	}

	if stderrPipe != nil {
		go func() {
			scanner := bufio.NewScanner(stderrPipe)
			for scanner.Scan() {
				cfg.OnStderr(scanner.Text())
			}
		}()
	}

	// Line-by-line stdout capture when no processStdout consumer is provided.
	if stdout != nil && processStdout == nil && cfg.OnStdout != nil {
		go func() {
			scanner := bufio.NewScanner(stdout)
			for scanner.Scan() {
				cfg.OnStdout(scanner.Text())
			}
		}()
	}

	if cfg.WriteInput != nil {
		go func() {
			cfg.WriteInput(stdin)
			_ = stdin.Close()
		}()
	} else {
		_ = stdin.Close()
	}

	if processStdout != nil {
		if err := processStdout(stdout); err != nil {
			_ = cmd.Wait()
			return err
		}
	}

	return cmd.Wait()
}

// RunCSVPipeline runs a binary whose stdout is CSV with a header row.
// It calls onRow for each data row with the parsed record and column index.
func RunCSVPipeline(ctx context.Context, cfg PipelineConfig, onRow func(record []string, colIdx map[string]int)) error {
	return RunPipeline(ctx, cfg, func(stdout io.Reader) error {
		reader := csv.NewReader(stdout)
		reader.FieldsPerRecord = -1

		header, err := reader.Read()
		if err != nil {
			return fmt.Errorf("read csv header: %w", err)
		}
		colIdx := MakeColIndex(header)

		for {
			record, err := reader.Read()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				continue
			}
			onRow(record, colIdx)
		}
	})
}
