// Package reranker provides in-process inference for the Phase 2 LTR model.
package reranker

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
)

// Model is a small XGBoost JSON predictor for non-categorical gbtree models.
type Model struct {
	BaseScore   float32
	TailPenalty float32
	Trees       []Tree
}

// Tree stores the array-based representation emitted by XGBoost save_model.
type Tree struct {
	BaseWeights     []float32 `json:"base_weights"`
	DefaultLeft     []int     `json:"default_left"`
	LeftChildren    []int     `json:"left_children"`
	RightChildren   []int     `json:"right_children"`
	SplitConditions []float32 `json:"split_conditions"`
	SplitIndices    []int     `json:"split_indices"`
	SplitType       []int     `json:"split_type"`
}

// LoadXGBoostJSON loads an XGBoost JSON model saved via Booster.save_model.
func LoadXGBoostJSON(path string, tailPenalty float32) (*Model, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var raw struct {
		Learner struct {
			Attributes struct {
				BestIteration string `json:"best_iteration"`
			} `json:"attributes"`
			GradientBooster struct {
				Model struct {
					Trees []Tree `json:"trees"`
				} `json:"model"`
			} `json:"gradient_booster"`
			LearnerModelParam struct {
				BaseScore string `json:"base_score"`
			} `json:"learner_model_param"`
		} `json:"learner"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}

	baseScore, err := parseXGBoostFloat(raw.Learner.LearnerModelParam.BaseScore)
	if err != nil {
		return nil, fmt.Errorf("parse base_score: %w", err)
	}

	trees := raw.Learner.GradientBooster.Model.Trees
	if len(trees) == 0 {
		return nil, fmt.Errorf("model has no trees")
	}
	for i := range trees {
		if err := trees[i].validate(); err != nil {
			return nil, fmt.Errorf("tree %d: %w", i, err)
		}
	}

	return &Model{
		BaseScore:   baseScore,
		TailPenalty: tailPenalty,
		Trees:       trees,
	}, nil
}

// Predict returns the model score for one feature row.
func (m *Model) Predict(features []float32) float32 {
	score := m.BaseScore
	for i := range m.Trees {
		score += m.Trees[i].predict(features)
	}
	if m.TailPenalty != 0 && len(features) > 7 {
		score -= m.TailPenalty * features[7]
	}
	return score
}

// PredictBatch scores rows into dst. If dst is too small, a new slice is
// allocated. The returned slice has len(rows).
func (m *Model) PredictBatch(rows [][]float32, dst []float32) []float32 {
	if cap(dst) < len(rows) {
		dst = make([]float32, len(rows))
	} else {
		dst = dst[:len(rows)]
	}
	for i := range rows {
		dst[i] = m.Predict(rows[i])
	}
	return dst
}

func (t *Tree) predict(features []float32) float32 {
	node := 0
	for {
		left := t.LeftChildren[node]
		right := t.RightChildren[node]
		if left < 0 && right < 0 {
			return t.BaseWeights[node]
		}

		featureIdx := t.SplitIndices[node]
		var value float32
		missing := featureIdx < 0 || featureIdx >= len(features)
		if !missing {
			value = features[featureIdx]
			missing = math.IsNaN(float64(value))
		}

		if missing {
			if t.DefaultLeft[node] != 0 {
				node = left
			} else {
				node = right
			}
			continue
		}
		if value < t.SplitConditions[node] {
			node = left
		} else {
			node = right
		}
	}
}

func (t *Tree) validate() error {
	n := len(t.BaseWeights)
	if n == 0 {
		return fmt.Errorf("empty tree")
	}
	if len(t.LeftChildren) != n || len(t.RightChildren) != n ||
		len(t.SplitConditions) != n || len(t.SplitIndices) != n ||
		len(t.DefaultLeft) != n {
		return fmt.Errorf("mismatched tree array lengths")
	}
	for _, st := range t.SplitType {
		if st != 0 {
			return fmt.Errorf("categorical splits are not supported")
		}
	}
	return nil
}

func parseXGBoostFloat(s string) (float32, error) {
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		s = s[1 : len(s)-1]
	}
	v, err := strconv.ParseFloat(s, 32)
	return float32(v), err
}
