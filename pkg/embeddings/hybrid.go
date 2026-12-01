package embeddings

import (
	"context"
	"fmt"
	"sort"
)

// DefaultRRFK is the standard Reciprocal Rank Fusion smoothing constant.
const DefaultRRFK = 60

// HybridSearchOptions configures Reciprocal Rank Fusion weighting and smoothing.
type HybridSearchOptions struct {
	RRFK         int
	VectorWeight float64
	BM25Weight   float64
}

func normalizeHybridOptions(opts HybridSearchOptions) HybridSearchOptions {
	if opts.RRFK <= 0 {
		opts.RRFK = DefaultRRFK
	}
	if opts.VectorWeight <= 0 {
		opts.VectorWeight = 1.0
	}
	if opts.BM25Weight <= 0 {
		opts.BM25Weight = 1.0
	}
	return opts
}

// FuseRRF merges vector search results and BM25 lexical results using
// Reciprocal Rank Fusion: score(d) = sum_i weight_i / (k + rank_i(d)),
// where rank_i(d) is 1-based.
func FuseRRF(vectorResults SearchResults, bm25Results []BM25Result, k int, topK int) SearchResults {
	return FuseRRFWithOptions(vectorResults, bm25Results, HybridSearchOptions{RRFK: k}, topK)
}

// FuseRRFWithOptions merges vector and BM25 rankings using configurable RRF weights and k.
func FuseRRFWithOptions(
	vectorResults SearchResults,
	bm25Results []BM25Result,
	opts HybridSearchOptions,
	topK int,
) SearchResults {
	opts = normalizeHybridOptions(opts)

	type accumulator struct {
		result SearchResult
	}

	merged := make(map[string]*accumulator, len(vectorResults)+len(bm25Results))

	for i, vr := range vectorResults {
		if vr.ID == "" {
			continue
		}
		rrf := opts.VectorWeight / float64(opts.RRFK+i+1)
		acc, exists := merged[vr.ID]
		if !exists {
			acc = &accumulator{
				result: SearchResult{
					ID:          vr.ID,
					Content:     vr.Content,
					Metadata:    cloneMetadata(vr.Metadata),
					VectorScore: vr.Similarity,
				},
			}
			merged[vr.ID] = acc
		} else if vr.Similarity > acc.result.VectorScore {
			acc.result.VectorScore = vr.Similarity
		}
		acc.result.Similarity += rrf
	}

	for i, br := range bm25Results {
		if br.ID == "" {
			continue
		}
		rrf := opts.BM25Weight / float64(opts.RRFK+i+1)
		acc, exists := merged[br.ID]
		if !exists {
			acc = &accumulator{
				result: SearchResult{
					ID:        br.ID,
					Content:   br.Content,
					Metadata:  cloneMetadata(br.Metadata),
					BM25Score: br.Score,
				},
			}
			merged[br.ID] = acc
		} else {
			if acc.result.Content == "" {
				acc.result.Content = br.Content
			}
			if len(acc.result.Metadata) == 0 && len(br.Metadata) > 0 {
				acc.result.Metadata = cloneMetadata(br.Metadata)
			}
			acc.result.BM25Score = br.Score
		}
		acc.result.Similarity += rrf
	}

	if len(merged) == 0 {
		return nil
	}

	results := make(SearchResults, 0, len(merged))
	for _, acc := range merged {
		results = append(results, acc.result)
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].Similarity != results[j].Similarity {
			return results[i].Similarity > results[j].Similarity
		}
		if results[i].BM25Score != results[j].BM25Score {
			return results[i].BM25Score > results[j].BM25Score
		}
		if results[i].VectorScore != results[j].VectorScore {
			return results[i].VectorScore > results[j].VectorScore
		}
		return results[i].ID < results[j].ID
	})

	if topK > 0 && len(results) > topK {
		return results[:topK]
	}
	return results
}

// HybridSearch combines dense vector similarity ranking with code-aware BM25
// lexical ranking using Reciprocal Rank Fusion (default k=60). Unlike Search,
// HybridSearch does not discard results below a fixed cosine threshold, allowing
// exact symbol matches and semantic matches to reinforce each other.
func (s *Searcher) HybridSearch(ctx context.Context, query string, topK int) (SearchResults, error) {
	return s.HybridSearchWithOptions(ctx, query, topK, HybridSearchOptions{RRFK: DefaultRRFK})
}

// HybridSearchWithOptions runs hybrid vector + BM25 search with custom RRF options.
func (s *Searcher) HybridSearchWithOptions(
	ctx context.Context,
	query string,
	topK int,
	opts HybridSearchOptions,
) (SearchResults, error) {
	if s == nil {
		return nil, fmt.Errorf("searcher not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	if err := s.ensureIndexesSynced(ctx); err != nil {
		return nil, fmt.Errorf("sync search indexes: %w", err)
	}

	candidateLimit := 0
	if topK > 0 {
		candidateLimit = topK * 4
		if candidateLimit < 50 {
			candidateLimit = 50
		}
	}

	var vectorResults SearchResults
	if s.provider != nil {
		queryEmbedding, err := s.provider.Embed(ctx, query)
		if err != nil {
			return nil, fmt.Errorf("failed to generate query embedding: %w", err)
		}
		vectorResults = s.vectorIndex.Search(queryEmbedding, candidateLimit)
	}

	bm25Results := s.bm25Index.Search(query, candidateLimit)
	return FuseRRFWithOptions(vectorResults, bm25Results, opts, topK), nil
}
