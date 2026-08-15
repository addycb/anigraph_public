package textembed

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestBuildBlob(t *testing.T) {
	tests := []struct {
		name        string
		title, desc string
		genres      []string
		tags        []string
		want        string
	}{
		{
			name:   "all fields, html stripped and entities decoded",
			title:  "Cowboy Bebop",
			desc:   "In <i>2071</i>,&nbsp;humanity&hellip;<br>bounty hunters.",
			genres: []string{"Action", "Sci-Fi"},
			tags:   []string{"Space", "Episodic"},
			// HTML tags collapse to spaces (so </i> and <br> become word breaks)
			// and Fields() normalizes runs of whitespace to single spaces.
			want: "Cowboy Bebop\nIn 2071 , humanity… bounty hunters.\nAction, Sci-Fi\nSpace, Episodic",
		},
		{
			name:   "no description still produces a blob",
			title:  "Some Show",
			genres: []string{"Comedy"},
			tags:   []string{"School"},
			want:   "Some Show\nComedy\nSchool",
		},
		{
			name: "nothing to embed yields empty string",
			want: "",
		},
		{
			name:  "whitespace-only description is dropped",
			title: "T",
			desc:  "   <br>  ",
			want:  "T",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildBlob(tt.title, tt.desc, tt.genres, tt.tags)
			if got != tt.want {
				t.Fatalf("buildBlob() =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

func TestTruncateRunes(t *testing.T) {
	// Multibyte runes must not be split.
	s := strings.Repeat("é", 100)
	got := truncateRunes(s, 10)
	if n := len([]rune(got)); n != 10 {
		t.Fatalf("rune count = %d, want 10", n)
	}
	if !strings.HasPrefix(s, got) {
		t.Fatalf("truncated value is not a prefix of input")
	}
	if truncateRunes("short", 100) != "short" {
		t.Fatalf("under-limit string should be returned unchanged")
	}
}

// stubEmbedder returns deterministic vectors of the requested dims without
// any network call. It can cancel a context after a set number of calls to
// exercise graceful mid-run stop.
type stubEmbedder struct {
	mu        sync.Mutex
	calls     int
	cancelAt  int                // cancel ctx after this many calls (0 = never)
	cancel    context.CancelFunc // used when cancelAt > 0
	lastDims  int
	lastModel string
}

func (s *stubEmbedder) Embed(ctx context.Context, inputs []string, model string, dims int) ([][]float32, error) {
	s.mu.Lock()
	s.calls++
	s.lastDims = dims
	s.lastModel = model
	hitCancel := s.cancelAt > 0 && s.calls >= s.cancelAt && s.cancel != nil
	s.mu.Unlock()

	out := make([][]float32, len(inputs))
	for i := range inputs {
		v := make([]float32, dims)
		v[0] = float32(i) // distinguishable, length == dims
		out[i] = v
	}
	if hitCancel {
		s.cancel() // next ctx check between batches will observe cancellation
	}
	return out, nil
}

// TestRunBackfill_DB exercises the full backfill loop (candidate selection,
// embedding, upsert, resumability, graceful stop) against a real Postgres
// with the live anime schema. Gated on TEXTEMBED_TEST_DB, e.g.:
//
//	TEXTEMBED_TEST_DB='postgres://anigraph:anigraph@localhost:5432/anigraph' \
//	  go test ./internal/textembed/ -run TestRunBackfill_DB -v
func TestRunBackfill_DB(t *testing.T) {
	dsn := os.Getenv("TEXTEMBED_TEST_DB")
	if dsn == "" {
		t.Skip("set TEXTEMBED_TEST_DB to run the DB-backed backfill test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	// Cleanups run LIFO: register Close first so the row-cleanup below runs
	// before the pool is closed.
	t.Cleanup(pool.Close)

	// Run against a clean slate and leave it clean. (Local dev table only.)
	mustExec(t, pool, "DELETE FROM anime_text_embedding")
	t.Cleanup(func() { mustExec(t, pool, "DELETE FROM anime_text_embedding") })

	const dims = 8
	opts := Options{Limit: 5, BatchSize: 2, Dims: dims, Model: "stub-model"}

	// First run: embed 5 candidates.
	stub := &stubEmbedder{}
	res, err := RunBackfill(ctx, pool, stub, opts, &Progress{})
	if err != nil {
		t.Fatalf("run 1: %v", err)
	}
	if res.OK != 5 || res.Candidates != 5 {
		t.Fatalf("run 1: OK=%d candidates=%d, want 5/5", res.OK, res.Candidates)
	}
	if got := countRows(t, pool); got != 5 {
		t.Fatalf("run 1: %d rows written, want 5", got)
	}
	if stub.lastDims != dims || stub.lastModel != "stub-model" {
		t.Fatalf("opts not threaded to embedder: dims=%d model=%q", stub.lastDims, stub.lastModel)
	}
	// Every stored vector has the requested dimensionality.
	if bad := countRows(t, pool, "WHERE dims <> $1", dims); bad != 0 {
		t.Fatalf("%d rows have wrong dims", bad)
	}
	firstIDs := rowIDs(t, pool)

	// Second run: must skip the already-embedded rows and embed the NEXT 5.
	res2, err := RunBackfill(ctx, pool, &stubEmbedder{}, opts, &Progress{})
	if err != nil {
		t.Fatalf("run 2: %v", err)
	}
	if res2.OK != 5 {
		t.Fatalf("run 2: OK=%d, want 5 new rows", res2.OK)
	}
	if got := countRows(t, pool); got != 10 {
		t.Fatalf("run 2: %d total rows, want 10 (no re-embed of first batch)", got)
	}
	for _, id := range firstIDs {
		if !rowExists(t, pool, id) {
			t.Fatalf("run 2 dropped first-run row %d", id)
		}
	}

	// Third run: graceful stop. Cancel after the 1st of (5/batch=2 -> 3) batches;
	// the loop should commit that batch then exit with context.Canceled.
	mustExec(t, pool, "DELETE FROM anime_text_embedding")
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopStub := &stubEmbedder{cancelAt: 1, cancel: cancel}
	res3, err := RunBackfill(sctx, pool, stopStub, Options{Limit: 10, BatchSize: 2, Dims: dims, Model: "stub-model"}, &Progress{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run 3: err=%v, want context.Canceled", err)
	}
	rows := countRows(t, pool)
	if rows == 0 {
		t.Fatalf("run 3: graceful stop committed nothing")
	}
	if rows != res3.OK {
		t.Fatalf("run 3: committed %d rows but result reports OK=%d", rows, res3.OK)
	}
	if rows >= 10 {
		t.Fatalf("run 3: stop did not interrupt (%d rows)", rows)
	}
	t.Logf("graceful stop committed %d rows before exiting", rows)
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

func countRows(t *testing.T, pool *pgxpool.Pool, where ...any) int {
	t.Helper()
	sql := "SELECT count(*) FROM anime_text_embedding"
	var args []any
	if len(where) > 0 {
		sql += " " + where[0].(string)
		args = where[1:]
	}
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func rowIDs(t *testing.T, pool *pgxpool.Pool) []int {
	t.Helper()
	rows, err := pool.Query(context.Background(), "SELECT anime_id FROM anime_text_embedding ORDER BY anime_id")
	if err != nil {
		t.Fatalf("ids: %v", err)
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan id: %v", err)
		}
		ids = append(ids, id)
	}
	return ids
}

func rowExists(t *testing.T, pool *pgxpool.Pool, id int) bool {
	t.Helper()
	var exists bool
	if err := pool.QueryRow(context.Background(),
		"SELECT EXISTS(SELECT 1 FROM anime_text_embedding WHERE anime_id=$1)", id).Scan(&exists); err != nil {
		t.Fatalf("exists: %v", err)
	}
	return exists
}
