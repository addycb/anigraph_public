package reranker

import (
	"math"
	"os"
	"testing"
)

func TestPredictMatchesXGBoostPython(t *testing.T) {
	path := "../../../pipeline/recsys/output/reranker.json"
	if _, err := os.Stat(path); err != nil {
		t.Skipf("model fixture not present: %v", err)
	}
	model, err := LoadXGBoostJSON(path, 0)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		features []float32
		want     float32
	}{
		{
			features: []float32{0.738437, 1, 1.8129, 0.535856, 0.3, 1, 0.000132956, 13.1764, 81, 2, 5.26786, 81.2435, 13.2535, 5.02763, 1, 0, 0},
			want:     -2.9309852,
		},
		{
			features: []float32{0.673626, 0.5, 0.615582, 0.453733, 0.3, 1, 0.000521249, 11.4586, 76, 0, 5.26786, 81.2435, 13.2535, 5.02763, 1, 0, 0},
			want:     -3.2628684,
		},
		{
			features: []float32{0.671373, 0.333333, 1.55061, 0.511172, 0.3, 1, 0.000120104, 12.8328, 82, 3, 5.26786, 81.2435, 13.2535, 5.02763, 1, 0, 0},
			want:     -2.9320285,
		},
	}

	for _, tt := range tests {
		got := model.Predict(tt.features)
		if math.Abs(float64(got-tt.want)) > 1e-5 {
			t.Fatalf("Predict() = %.8f, want %.8f", got, tt.want)
		}
	}
}

func TestTailPenalty(t *testing.T) {
	model := &Model{TailPenalty: 0.5}
	got := model.Predict([]float32{0, 0, 0, 0, 0, 0, 0, 10})
	if got != -5 {
		t.Fatalf("Predict() = %v, want -5", got)
	}
}
