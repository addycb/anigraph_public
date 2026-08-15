package daily

// AgentState is the per-run mutable state shared between the loop and
// the tool implementations. It tracks the thesis commitments, the
// caps, and — crucially — the evidence chain: every anime_id and
// (anime_id, post_id) pair that has appeared in a tool result, so
// finish() can mechanically verify the LLM isn't hallucinating.

// Hard caps. Centralized here so they're easy to find/tune without
// digging through tools.go.
const (
	MaxToolCalls     = 20
	MaxDescribeCalls = 8
	MaxRevisions     = 2
)

// RevisionEntry records one revise_thesis call for the artifact's
// "how this was made" disclosure.
type RevisionEntry struct {
	PriorAudience string `json:"prior_audience"`
	PriorThesis   string `json:"prior_thesis"`
	NewAudience   string `json:"new_audience"`
	NewThesis     string `json:"new_thesis"`
	Reason        string `json:"reason"`
}

// FinishedPick is one entry in the published artifact.
type FinishedPick struct {
	AnimeID        int    `json:"anime_id"`
	BridgeSentence string `json:"bridge_sentence"`
	ClipPostID     int    `json:"clip_post_id"`
}

// FinishedArtifact is what finish() builds. The pipeline then attaches
// reel_path / poster_path and persists to daily_artifact.
type FinishedArtifact struct {
	Title           string         `json:"title"`
	Audience        string         `json:"audience"`
	ThesisParagraph string         `json:"thesis_paragraph"`
	Picks           []FinishedPick `json:"picks"`
}

// AgentState — see file header.
type AgentState struct {
	// Kind is the artifact kind chosen by the selector (not the LLM).
	// runFinish uses it to apply per-kind validation (picks count,
	// whether clip_post_id is required, etc.).
	Kind ArtifactKind

	ThesisCommitted bool
	Audience        string
	Thesis          string

	ToolCalls     int
	DescribeCalls int
	Revisions     int

	// ToolCallsByName counts dispatches per tool (including rejected
	// ones, since the model still spent context on them). Used in
	// post-run logging to spot tools the model is neglecting.
	ToolCallsByName map[string]int

	RevisionLog []RevisionEntry
	Final       *FinishedArtifact

	// LastTerminatorError holds the last rejection message from
	// commit_thesis / revise_thesis / finish. Surfaced in the
	// "exited loop without finishing" error so debugging doesn't
	// require re-reading the full transcript.
	LastTerminatorError string

	// Evidence: anime_ids that have appeared in any tool result, and
	// clip post_ids that have appeared in a get_sakuga_clips result
	// for that anime. The maps make finish-time validation O(1).
	seenAnime     map[int]bool
	seenClipPairs map[int]map[int]bool // anime_id -> post_id -> true
}

func NewAgentState() *AgentState {
	return &AgentState{
		seenAnime:       map[int]bool{},
		seenClipPairs:   map[int]map[int]bool{},
		ToolCallsByName: map[string]int{},
	}
}

func (s *AgentState) recordAnime(animeID int) {
	if animeID == 0 {
		return
	}
	s.seenAnime[animeID] = true
}

func (s *AgentState) recordClipForAnime(animeID, postID int) {
	if animeID == 0 || postID == 0 {
		return
	}
	s.seenAnime[animeID] = true
	m, ok := s.seenClipPairs[animeID]
	if !ok {
		m = map[int]bool{}
		s.seenClipPairs[animeID] = m
	}
	m[postID] = true
}

func (s *AgentState) sawAnime(animeID int) bool     { return s.seenAnime[animeID] }
func (s *AgentState) sawClipForAnime(a, p int) bool { return s.seenClipPairs[a][p] }
