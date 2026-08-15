package daily

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPersistJudgeFlags(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DAILY_REEL_ROOT", dir)

	rec := judgeRunRecord{
		Date:         "2026-05-24",
		Kind:         "pair",
		At:           time.Now().UTC(),
		EditsApplied: 1,
		ProseChanged: true,
		Flags: []proseFlag{{
			Span: "proving consciousness needs no pulse", Category: "OVERCLAIM",
			RecommendChange: true, Rewrite: "suggesting consciousness needs no pulse",
		}},
	}
	persistJudgeFlags(rec)
	persistJudgeFlags(rec) // second run should append, not overwrite

	data, err := os.ReadFile(filepath.Join(dir, judgeFlagsFile))
	if err != nil {
		t.Fatalf("read flag log: %v", err)
	}
	var lines int
	for _, ln := range splitLines(data) {
		if len(ln) == 0 {
			continue
		}
		var got judgeRunRecord
		if err := json.Unmarshal(ln, &got); err != nil {
			t.Fatalf("line not valid JSON: %v\n%s", err, ln)
		}
		if got.Kind != "pair" || len(got.Flags) != 1 {
			t.Fatalf("unexpected record: %+v", got)
		}
		lines++
	}
	if lines != 2 {
		t.Fatalf("want 2 appended records, got %d", lines)
	}
}

func splitLines(b []byte) [][]byte {
	var out [][]byte
	start := 0
	for i, c := range b {
		if c == '\n' {
			out = append(out, b[start:i])
			start = i + 1
		}
	}
	if start < len(b) {
		out = append(out, b[start:])
	}
	return out
}
