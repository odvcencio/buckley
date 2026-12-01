package embeddings

import (
	"math"
	"sort"
	"strings"
	"sync"
	"unicode"
)

const (
	// DefaultBM25K1 controls term-frequency saturation in Okapi BM25.
	DefaultBM25K1 = 1.2
	// DefaultBM25B controls document-length normalization in Okapi BM25.
	DefaultBM25B = 0.75
)

// BM25Document represents a text document indexed by BM25Index.
type BM25Document struct {
	ID       string
	Path     string
	Content  string
	Metadata map[string]string
}

// BM25Result holds a BM25 search hit and its relevance score.
type BM25Result struct {
	ID       string
	Content  string
	Score    float64
	Metadata map[string]string
}

// BM25Option configures a BM25Index.
type BM25Option func(*BM25Index)

// WithBM25K1 sets the term-frequency saturation parameter k1.
func WithBM25K1(k1 float64) BM25Option {
	return func(idx *BM25Index) {
		if k1 >= 0 {
			idx.k1 = k1
		}
	}
}

// WithBM25B sets the length-normalization parameter b in [0, 1].
func WithBM25B(b float64) BM25Option {
	return func(idx *BM25Index) {
		if b >= 0 && b <= 1 {
			idx.b = b
		}
	}
}

type bm25StoredDoc struct {
	doc      BM25Document
	length   int
	termFreq map[string]int
}

// BM25Index is a thread-safe, zero-dependency inverted index using Okapi BM25 scoring.
type BM25Index struct {
	mu          sync.RWMutex
	k1          float64
	b           float64
	docs        map[string]*bm25StoredDoc
	postings    map[string]map[string]int
	totalDocLen int
}

// NewBM25Index creates a new BM25Index with default Okapi BM25 parameters.
func NewBM25Index(opts ...BM25Option) *BM25Index {
	idx := &BM25Index{
		k1:       DefaultBM25K1,
		b:        DefaultBM25B,
		docs:     make(map[string]*bm25StoredDoc),
		postings: make(map[string]map[string]int),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(idx)
		}
	}
	return idx
}

// Upsert inserts or replaces a document in the BM25 index.
func (idx *BM25Index) Upsert(doc BM25Document) {
	if idx == nil || doc.ID == "" {
		return
	}
	stored := buildBM25Doc(doc)

	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.deleteLocked(doc.ID)
	idx.insertLocked(stored)
}

// Delete removes a document by ID from the BM25 index.
func (idx *BM25Index) Delete(id string) bool {
	if idx == nil || id == "" {
		return false
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	return idx.deleteLocked(id)
}

// Clear removes all documents from the BM25 index.
func (idx *BM25Index) Clear() {
	if idx == nil {
		return
	}
	idx.mu.Lock()
	idx.docs = make(map[string]*bm25StoredDoc)
	idx.postings = make(map[string]map[string]int)
	idx.totalDocLen = 0
	idx.mu.Unlock()
}

// Rebuild replaces all indexed documents in a single lock acquisition.
func (idx *BM25Index) Rebuild(docs []BM25Document) {
	if idx == nil {
		return
	}

	built := make([]*bm25StoredDoc, 0, len(docs))
	for _, doc := range docs {
		if doc.ID == "" {
			continue
		}
		built = append(built, buildBM25Doc(doc))
	}

	idx.mu.Lock()
	idx.docs = make(map[string]*bm25StoredDoc, len(built))
	idx.postings = make(map[string]map[string]int)
	idx.totalDocLen = 0
	for _, stored := range built {
		idx.deleteLocked(stored.doc.ID)
		idx.insertLocked(stored)
	}
	idx.mu.Unlock()
}

// Len returns the number of indexed documents.
func (idx *BM25Index) Len() int {
	if idx == nil {
		return 0
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return len(idx.docs)
}

// Search scores documents against query using Okapi BM25 and returns up to topK matches.
func (idx *BM25Index) Search(query string, topK int) []BM25Result {
	return idx.SearchFiltered(query, topK, nil)
}

// SearchFiltered scores documents matching predicate against query using Okapi BM25.
func (idx *BM25Index) SearchFiltered(query string, topK int, predicate func(BM25Document) bool) []BM25Result {
	if idx == nil {
		return nil
	}
	rawTerms := TokenizeCode(query)
	if len(rawTerms) == 0 {
		return nil
	}

	seen := make(map[string]struct{}, len(rawTerms))
	queryTerms := make([]string, 0, len(rawTerms))
	for _, term := range rawTerms {
		if _, dup := seen[term]; dup {
			continue
		}
		seen[term] = struct{}{}
		queryTerms = append(queryTerms, term)
	}

	idx.mu.RLock()
	n := len(idx.docs)
	if n == 0 {
		idx.mu.RUnlock()
		return nil
	}
	avgDocLen := float64(idx.totalDocLen) / float64(n)
	if avgDocLen <= 0 {
		avgDocLen = 1.0
	}

	scores := make(map[string]float64)
	for _, term := range queryTerms {
		posting, ok := idx.postings[term]
		if !ok || len(posting) == 0 {
			continue
		}
		df := len(posting)
		// Non-negative Lucene/RSJ IDF so small corpora still score positively.
		idf := math.Log(1.0 + (float64(n-df)+0.5)/(float64(df)+0.5))

		for docID, tf := range posting {
			stored := idx.docs[docID]
			if stored == nil {
				continue
			}
			if predicate != nil && !predicate(stored.doc) {
				continue
			}
			tfFloat := float64(tf)
			denom := tfFloat + idx.k1*(1.0-idx.b+idx.b*float64(stored.length)/avgDocLen)
			scores[docID] += idf * (tfFloat * (idx.k1 + 1.0)) / denom
		}
	}

	results := make([]BM25Result, 0, len(scores))
	for docID, score := range scores {
		if score <= 0 {
			continue
		}
		stored := idx.docs[docID]
		if stored == nil {
			continue
		}
		results = append(results, BM25Result{
			ID:       stored.doc.ID,
			Content:  stored.doc.Content,
			Score:    score,
			Metadata: cloneMetadata(stored.doc.Metadata),
		})
	}
	idx.mu.RUnlock()

	sort.Slice(results, func(i, j int) bool {
		if results[i].Score != results[j].Score {
			return results[i].Score > results[j].Score
		}
		return results[i].ID < results[j].ID
	})

	if topK > 0 && len(results) > topK {
		return results[:topK]
	}
	return results
}

func (idx *BM25Index) insertLocked(stored *bm25StoredDoc) {
	if idx.docs == nil {
		idx.docs = make(map[string]*bm25StoredDoc)
	}
	if idx.postings == nil {
		idx.postings = make(map[string]map[string]int)
	}
	idx.docs[stored.doc.ID] = stored
	idx.totalDocLen += stored.length
	for term, tf := range stored.termFreq {
		p := idx.postings[term]
		if p == nil {
			p = make(map[string]int)
			idx.postings[term] = p
		}
		p[stored.doc.ID] = tf
	}
}

func (idx *BM25Index) deleteLocked(id string) bool {
	existing, ok := idx.docs[id]
	if !ok {
		return false
	}
	idx.totalDocLen -= existing.length
	if idx.totalDocLen < 0 {
		idx.totalDocLen = 0
	}
	for term := range existing.termFreq {
		if p, ok := idx.postings[term]; ok {
			delete(p, id)
			if len(p) == 0 {
				delete(idx.postings, term)
			}
		}
	}
	delete(idx.docs, id)
	return true
}

func buildBM25Doc(doc BM25Document) *bm25StoredDoc {
	combined := doc.Content
	if doc.Path != "" {
		if combined != "" {
			combined = doc.Path + "\n" + combined
		} else {
			combined = doc.Path
		}
	}

	tokens := TokenizeCode(combined)
	tf := make(map[string]int, len(tokens))
	for _, tok := range tokens {
		tf[tok]++
	}

	return &bm25StoredDoc{
		doc: BM25Document{
			ID:       doc.ID,
			Path:     doc.Path,
			Content:  doc.Content,
			Metadata: cloneMetadata(doc.Metadata),
		},
		length:   len(tokens),
		termFreq: tf,
	}
}

// TokenizeCode splits source code, file paths, and natural-language queries into
// normalized lowercase tokens. It splits dotted/slashed paths, snake_case,
// camelCase, PascalCase, acronyms (e.g. HTTPServer -> http, server), and
// letter/digit boundaries while also preserving compound identifiers for exact
// symbol matching.
func TokenizeCode(text string) []string {
	if text == "" {
		return nil
	}

	var tokens []string
	var seg strings.Builder

	flushSegment := func() {
		if seg.Len() == 0 {
			return
		}
		raw := seg.String()
		seg.Reset()
		emitIdentifierTokens(raw, &tokens)
	}

	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			seg.WriteRune(r)
		} else {
			flushSegment()
		}
	}
	flushSegment()

	return tokens
}

func emitIdentifierTokens(raw string, out *[]string) {
	trimmed := strings.Trim(raw, "_")
	if trimmed == "" {
		return
	}

	underscoreParts := strings.Split(trimmed, "_")
	subCount := 0
	var lastSingle string

	for _, part := range underscoreParts {
		if part == "" {
			continue
		}
		camelParts := splitCamelAndDigits(part)
		for _, cp := range camelParts {
			lower := strings.ToLower(cp)
			if lower == "" {
				continue
			}
			*out = append(*out, lower)
			lastSingle = lower
			subCount++
		}
		if len(camelParts) > 1 && len(underscoreParts) > 1 {
			*out = append(*out, strings.ToLower(part))
		}
	}

	// Preserve full compound identifier when split so exact symbol queries get an extra match.
	fullLower := strings.ToLower(trimmed)
	if subCount > 1 && fullLower != lastSingle {
		*out = append(*out, fullLower)
	}
}

func splitCamelAndDigits(s string) []string {
	runes := []rune(s)
	n := len(runes)
	if n == 0 {
		return nil
	}

	var parts []string
	start := 0
	for i := 1; i < n; i++ {
		prev := runes[i-1]
		curr := runes[i]

		split := false
		switch {
		case unicode.IsLower(prev) && unicode.IsUpper(curr):
			split = true
		case unicode.IsUpper(prev) && unicode.IsUpper(curr) && i+1 < n && unicode.IsLower(runes[i+1]):
			split = true
		case unicode.IsLetter(prev) && unicode.IsDigit(curr):
			split = true
		case unicode.IsDigit(prev) && unicode.IsLetter(curr):
			split = true
		}

		if split {
			parts = append(parts, string(runes[start:i]))
			start = i
		}
	}
	parts = append(parts, string(runes[start:]))
	return parts
}
