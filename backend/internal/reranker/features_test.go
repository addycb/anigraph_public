package reranker

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// fixtureCSRRow is one row of a sparse matrix in the parity fixture.
type fixtureCSRRow struct {
	Indices []int32   `json:"indices"`
	Data    []float32 `json:"data"`
}

type fixtureItem struct {
	Pop         int64          `json:"pop"`
	MeanScore   float32        `json:"mean_score"`
	Year        *float32       `json:"year"`
	FranchiseID int64          `json:"franchise_id"`
	Top10Tags   []int32        `json:"top10_tags"`
	TagRow      fixtureCSRRow  `json:"tag_row"`
	Studio      []int32        `json:"studio"`
	StaffRow    fixtureCSRRow  `json:"staff_row"`
	EaseRow     *fixtureCSRRow `json:"ease_row"`
	DescHas     bool           `json:"desc_has"`
	DescRow     fixtureCSRRow  `json:"desc_row"`
	AxisHas     bool           `json:"axis_has"`
	AxisRow     fixtureCSRRow  `json:"axis_row"`
}

type fixtureCandidate struct {
	Idx       int     `json:"idx"`
	FoldinDot float32 `json:"foldin_dot"`
}

type fixtureUser struct {
	AnilistUserID    int64              `json:"anilist_user_id"`
	TrainIdxs        []int              `json:"train_idxs"`
	TrainScores      []float32          `json:"train_scores"`
	UserTagVec       []float32          `json:"user_tag_vec"`
	UserTop10Tags    []int32            `json:"user_top10_tags"`
	Candidates       []fixtureCandidate `json:"candidates"`
	ExpectedFeatures [][]float32        `json:"expected_features"`
}

type fixture struct {
	NItems int                     `json:"n_items"`
	NTags  int                     `json:"n_tags"`
	NStaff int                     `json:"n_staff"`
	NDesc  int                     `json:"n_desc"`
	NAxis  int                     `json:"n_axis"`
	Items  map[string]*fixtureItem `json:"items"`
	Users  []fixtureUser           `json:"users"`
}

func loadFixture(t *testing.T) *fixture {
	t.Helper()
	path := filepath.Join("testdata", "parity_features.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("parity fixture missing (%s); regenerate with pipeline/recsys/dump_parity_fixture.py", err)
	}
	var f fixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	return &f
}

// buildStatics reconstructs an ItemStatics whose referenced rows match what the
// Python pipeline produced. Unreferenced rows hold defaults that never get read.
func buildStatics(f *fixture) *ItemStatics {
	n := f.NItems
	out := &ItemStatics{
		AnimeIDs:    make([]int, n),
		IDToIdx:     make(map[int]int, n),
		Pop:         make([]int64, n),
		MeanScore:   make([]float32, n),
		Year:        make([]float32, n),
		FranchiseID: make([]int64, n),
		Top10Tags:   make([]map[int32]struct{}, n),
		StudioSets:  make([]map[int32]struct{}, n),
	}
	for i := range out.Year {
		out.Year[i] = float32(math.NaN())
	}
	for i := range out.FranchiseID {
		out.FranchiseID[i] = -1
	}
	for i := range out.Top10Tags {
		out.Top10Tags[i] = map[int32]struct{}{}
		out.StudioSets[i] = map[int32]struct{}{}
	}

	var allTag, allStaff, allEase, allDesc, allAxis []csrEntry
	if f.NDesc > 0 {
		out.DescHas = make([]bool, n)
	}
	if f.NAxis > 0 {
		out.AxisHas = make([]bool, n)
	}

	for idxStr, item := range f.Items {
		var idx int
		for _, c := range idxStr {
			idx = idx*10 + int(c-'0')
		}
		out.Pop[idx] = item.Pop
		out.MeanScore[idx] = item.MeanScore
		if item.Year != nil {
			out.Year[idx] = *item.Year
		}
		out.FranchiseID[idx] = item.FranchiseID
		for _, t := range item.Top10Tags {
			out.Top10Tags[idx][t] = struct{}{}
		}
		for _, s := range item.Studio {
			out.StudioSets[idx][s] = struct{}{}
		}
		for k, c := range item.TagRow.Indices {
			allTag = append(allTag, csrEntry{int32(idx), c, item.TagRow.Data[k]})
		}
		for k, c := range item.StaffRow.Indices {
			allStaff = append(allStaff, csrEntry{int32(idx), c, item.StaffRow.Data[k]})
		}
		if item.EaseRow != nil {
			for k, c := range item.EaseRow.Indices {
				allEase = append(allEase, csrEntry{int32(idx), c, item.EaseRow.Data[k]})
			}
		}
		if out.DescHas != nil {
			out.DescHas[idx] = item.DescHas
			for k, c := range item.DescRow.Indices {
				allDesc = append(allDesc, csrEntry{int32(idx), c, item.DescRow.Data[k]})
			}
		}
		if out.AxisHas != nil {
			out.AxisHas[idx] = item.AxisHas
			for k, c := range item.AxisRow.Indices {
				allAxis = append(allAxis, csrEntry{int32(idx), c, item.AxisRow.Data[k]})
			}
		}
	}

	out.TagMatrix = buildCSR(n, f.NTags, allTag)
	out.StaffMatrix = buildCSR(n, f.NStaff, allStaff)
	out.EaseB = buildCSR(n, n, allEase)
	if f.NDesc > 0 {
		out.DescMatrix = buildCSR(n, f.NDesc, allDesc)
	}
	if f.NAxis > 0 {
		out.AxisMatrix = buildCSR(n, f.NAxis, allAxis)
	}
	return out
}

func TestComputeFeaturesParity(t *testing.T) {
	f := loadFixture(t)
	statics := buildStatics(f)

	const tol = 1e-5
	for ui, u := range f.Users {
		userTop10 := make(map[int32]struct{}, len(u.UserTop10Tags))
		for _, t := range u.UserTop10Tags {
			userTop10[t] = struct{}{}
		}
		candidates := make([]Candidate, len(u.Candidates))
		for i, c := range u.Candidates {
			candidates[i] = Candidate(c)
		}

		got := statics.ComputeFeatures(FeatureInput{
			TrainIdxs:     u.TrainIdxs,
			TrainScores:   u.TrainScores,
			UserTagVec:    u.UserTagVec,
			UserTop10Tags: userTop10,
		}, candidates)

		if len(got) != len(u.ExpectedFeatures) {
			t.Fatalf("user %d: got %d feature rows, want %d", ui, len(got), len(u.ExpectedFeatures))
		}
		var maxAbs float64
		var worst struct {
			row, col int
			got, exp float32
		}
		for i := range got {
			nCmp := len(u.ExpectedFeatures[i])
			if nCmp > NumFeatures {
				nCmp = NumFeatures
			}
			for j := 0; j < nCmp; j++ {
				d := math.Abs(float64(got[i][j] - u.ExpectedFeatures[i][j]))
				if d > maxAbs {
					maxAbs = d
					worst.row = i
					worst.col = j
					worst.got = got[i][j]
					worst.exp = u.ExpectedFeatures[i][j]
				}
			}
		}
		if maxAbs > tol {
			t.Errorf("user %d (anilist=%d): max abs diff %.6g exceeds tol %.6g; row=%d feature=%s got=%g want=%g",
				ui, u.AnilistUserID, maxAbs, tol, worst.row, FeatureNames[worst.col], worst.got, worst.exp)
		} else {
			t.Logf("user %d (anilist=%d): max abs diff %.3g (n_cand=%d)", ui, u.AnilistUserID, maxAbs, len(got))
		}
	}
}
