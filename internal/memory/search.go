package memory

import "strings"

// MaxSearchLimit caps how many entries one memory search returns.
const MaxSearchLimit = 20

// DefaultSearchLimit is how many entries a memory search returns when the
// request names no limit (the API and `itervox action memory-search`).
const DefaultSearchLimit = 5

// MaxSearchQueryBytes caps a memory search query.
const MaxSearchQueryBytes = 2000

// Hit is one memory search result.
type Hit struct {
	Entry
	// Score is the entry's relevance: its BM25 score, or its reciprocal
	// rank fusion score when the search was hybrid. Only comparable within
	// one search.
	Score float64
}

// SearchEntries is the memory_search a running agent calls: it ranks
// entries against a free-text query for a run of profile exactly as run
// selection ranks them (only active entries in scope for the profile, one
// per id, BM25 fused with vec when vec has the query's vector) and returns
// the best limit (1..MaxSearchLimit) that match at all: share a term with
// the query or, when the search is hybrid, have a vector with a positive
// similarity to the query's (similar in meaning). Pinned entries get
// no priority (the run already has them) and there is no token budget.
// The returned mode is "bm25" or "hybrid".
func SearchEntries(entries []Entry, query, profile string, limit int, vec VectorLookup) ([]Hit, string) {
	limit = max(1, min(limit, MaxSearchLimit))
	t := SearchTarget(query, profile)
	ranked, mode := rank(applicable(entries, profile), t, vec)
	var out []Hit
	for _, s := range ranked {
		if s.score <= 0 {
			continue
		}
		out = append(out, Hit{Entry: s.Entry, Score: s.score})
		if len(out) == limit {
			break
		}
	}
	return out, mode
}

// SearchTarget is the target a memory search ranks against: the query as
// the title, bounded.
func SearchTarget(query, profile string) Target {
	query = strings.TrimSpace(query)
	query = truncateBytes(query, MaxSearchQueryBytes)
	return Target{Profile: profile, Title: query}
}
