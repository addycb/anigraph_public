package anilist

import (
	"context"
	"errors"
	"strings"
)

// IsBatchTooLargeError reports AniList query complexity failures caused by
// packing too many aliases into one GraphQL request.
func IsBatchTooLargeError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "max query complexity") ||
		strings.Contains(msg, "complexity error") ||
		strings.Contains(msg, "complexity")
}

// IsTimeoutError reports common timeout shapes from net/http and reverse proxies.
func IsTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "deadline exceeded") ||
		strings.Contains(msg, "context deadline exceeded")
}

// IsAliasNullOutError reports the case where AniList returned a Not Found
// error for at least one alias in a batched query, which causes its GraphQL
// endpoint to null out every alias's data — including aliases that would
// have succeeded. The remedy is to retry on a smaller batch (eventually a
// single alias, where the bad id is isolated).
func IsAliasNullOutError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "alias-null-out")
}

// IsAdaptiveBatchError reports errors where retrying smaller batches is useful.
func IsAdaptiveBatchError(err error) bool {
	return IsBatchTooLargeError(err) || IsTimeoutError(err) || IsAliasNullOutError(err)
}

// MaxPublicAPIPage is the highest top-level Page(page:N) value AniList accepts
// from the public GraphQL endpoint. Anything beyond returns status 400 with
// "Page exceeds maximum allowed for public API requests" — even with an OAuth
// token. The cap is on page number, not result count, and applies regardless
// of sort/filter (the 5000-result window can be re-shaped by filters but the
// 100-page ceiling is universal).
const MaxPublicAPIPage = 100

// IsPageCapError reports the AniList public-API page ceiling rejection. Treat
// as a graceful end-of-pagination signal — it is permanent and identical for
// every retry, so retrying just burns proxy budget. Callers should stop
// dispatching further pages and not record the page as a recoverable failure.
func IsPageCapError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "page exceeds maximum allowed")
}

// NotFoundAliasIndices scans GraphQL errors looking for "Not Found" / "Private"
// errors (deleted or banned entities) and returns the 0-based alias indices
// they correspond to, given a query layout where:
//
//   - line 1 is the opening `{`
//   - each alias spans `linesPerAlias` lines
//   - the first alias starts at line 2
//
// Returns the indices of the bad aliases, whether any Not Found errors were
// observed at all, and a non-nil error if a non-NotFound graphql error
// (other than complexity, which the caller handles separately) is present.
//
// Background: AniList nulls EVERY alias's data when any single alias 404s.
// Without identifying which aliases are bad, callers either fall into per-ID
// fallbacks (50× rate amplification) or treat the whole batch as failed
// (data loss). Parsing locations lets us prune the bad ids and retry the
// remaining batch as a whole.
func NotFoundAliasIndices(rawErrors []any, linesPerAlias int) (indices []int, hadNotFound bool, hardErr error) {
	if linesPerAlias <= 0 {
		linesPerAlias = 1
	}
	for _, raw := range rawErrors {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		msg, _ := m["message"].(string)
		lower := strings.ToLower(msg)

		if strings.Contains(lower, "not found") || strings.Contains(lower, "private") {
			hadNotFound = true
			locs, _ := m["locations"].([]any)
			for _, l := range locs {
				lm, ok := l.(map[string]any)
				if !ok {
					continue
				}
				lineF, ok := lm["line"].(float64)
				if !ok {
					continue
				}
				line := int(lineF)
				if line < 2 {
					continue
				}
				idx := (line - 2) / linesPerAlias
				indices = append(indices, idx)
			}
			continue
		}
		if strings.Contains(lower, "complexity") {
			// Caller's adaptive splitting handles this.
			continue
		}
		// Any other error is non-recoverable for this batch.
		hardErr = errors.New("graphql error: " + msg)
	}
	return indices, hadNotFound, hardErr
}
