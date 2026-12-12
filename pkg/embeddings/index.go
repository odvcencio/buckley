package embeddings

import (
	"container/heap"
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// VectorEntry holds a cached, pre-L2-normalized float32 vector and its metadata.
type VectorEntry struct {
	ID       string
	Content  string
	Vector   []float32
	ZeroNorm bool
	Metadata map[string]string
}

// RawVectorEntry represents an unnormalized embedding row loaded from persistence.
type RawVectorEntry struct {
	ID        string
	Content   string
	Embedding []float64
	Metadata  map[string]string
}

type tableWatermark struct {
	rowCount     int64
	maxUpdatedAt string
	maxCreatedAt string
	maxSourceMod string
	maxNumericID int64
}

type watermarkSpec struct {
	query            string
	hasUpdatedAt     bool
	hasCreatedAt     bool
	hasSourceModTime bool
	hasNumericID     bool
}

// VectorIndex caches pre-L2-normalized float32 vectors in memory for fast
// cosine-similarity search via normalized dot products.
type VectorIndex struct {
	mu          sync.RWMutex
	entries     []VectorEntry
	byID        map[string]int
	loaded      bool
	dirty       bool
	watermark   tableWatermark
	tableSpecs  map[string]watermarkSpec
	reloadCount atomic.Int64
}

// NewVectorIndex creates an empty thread-safe in-memory VectorIndex.
func NewVectorIndex() *VectorIndex {
	return &VectorIndex{
		byID:       make(map[string]int),
		tableSpecs: make(map[string]watermarkSpec),
	}
}

// Upsert inserts or updates an entry in memory with a pre-L2-normalized float32 vector.
// It also marks any cached SQLite sync watermark dirty so the next sync reconciles if needed.
func (v *VectorIndex) Upsert(id, content string, embedding []float64, metadata map[string]string) {
	if v == nil || id == "" {
		return
	}
	vec, zeroNorm := normalizeFloat32(embedding)
	entry := VectorEntry{
		ID:       id,
		Content:  content,
		Vector:   vec,
		ZeroNorm: zeroNorm,
		Metadata: cloneMetadata(metadata),
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if v.byID == nil {
		v.byID = make(map[string]int)
	}
	if idx, exists := v.byID[id]; exists {
		v.entries[idx] = entry
	} else {
		v.byID[id] = len(v.entries)
		v.entries = append(v.entries, entry)
	}
	v.dirty = true
}

// Delete removes an entry by ID from the in-memory index and invalidates the SQLite watermark.
func (v *VectorIndex) Delete(id string) bool {
	if v == nil || id == "" {
		return false
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	idx, exists := v.byID[id]
	if !exists {
		return false
	}

	lastIdx := len(v.entries) - 1
	if idx != lastIdx {
		moved := v.entries[lastIdx]
		v.entries[idx] = moved
		v.byID[moved.ID] = idx
	}
	v.entries[lastIdx] = VectorEntry{}
	v.entries = v.entries[:lastIdx]
	delete(v.byID, id)
	v.dirty = true
	return true
}

// Invalidate marks the cached SQLite snapshot stale so the next sync reloads from disk.
func (v *VectorIndex) Invalidate() {
	if v == nil {
		return
	}
	v.mu.Lock()
	v.dirty = true
	v.mu.Unlock()
}

// Clear removes all cached entries and resets SQLite sync state.
func (v *VectorIndex) Clear() {
	if v == nil {
		return
	}
	v.mu.Lock()
	v.entries = nil
	v.byID = make(map[string]int)
	v.loaded = false
	v.dirty = true
	v.watermark = tableWatermark{}
	v.mu.Unlock()
}

// Len returns the number of cached entries.
func (v *VectorIndex) Len() int {
	if v == nil {
		return 0
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	return len(v.entries)
}

// ReloadCount returns the number of times the index has performed a full reload from SQLite.
func (v *VectorIndex) ReloadCount() int64 {
	if v == nil {
		return 0
	}
	return v.reloadCount.Load()
}

// ReplaceAll replaces all in-memory entries with newly normalized vectors.
func (v *VectorIndex) ReplaceAll(raw []RawVectorEntry) {
	if v == nil {
		return
	}
	entries, byID := buildNormalizedEntries(raw)
	v.mu.Lock()
	v.entries = entries
	v.byID = byID
	v.loaded = true
	v.dirty = false
	v.mu.Unlock()
}

// SnapshotDocuments returns lightweight document copies (ID, Content, Metadata) for secondary indexes such as BM25.
func (v *VectorIndex) SnapshotDocuments() []BM25Document {
	if v == nil {
		return nil
	}
	v.mu.RLock()
	defer v.mu.RUnlock()

	docs := make([]BM25Document, len(v.entries))
	for i, entry := range v.entries {
		meta := cloneMetadata(entry.Metadata)
		docs[i] = BM25Document{
			ID:       entry.ID,
			Path:     meta["file"],
			Content:  entry.Content,
			Metadata: meta,
		}
	}
	return docs
}

// Search scores all cached vectors against query using normalized float32 dot products.
// If limit > 0, at most limit top-scoring results are returned.
func (v *VectorIndex) Search(query []float64, limit int) SearchResults {
	return v.SearchFiltered(query, limit, nil)
}

type scoredEntry struct {
	idx int
	id  string
	sim float64
}

// scoredHeap is a worst-first heap: the root is the weakest retained entry
// (lowest similarity, breaking ties by largest ID).
type scoredHeap []scoredEntry

func (h scoredHeap) Len() int { return len(h) }
func (h scoredHeap) Less(i, j int) bool {
	if h[i].sim != h[j].sim {
		return h[i].sim < h[j].sim
	}
	return h[i].id > h[j].id
}
func (h scoredHeap) Swap(i, j int)       { h[i], h[j] = h[j], h[i] }
func (h *scoredHeap) Push(x interface{}) { *h = append(*h, x.(scoredEntry)) }
func (h *scoredHeap) Pop() interface{} {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

func betterScored(sim float64, id string, worst scoredEntry) bool {
	if sim != worst.sim {
		return sim > worst.sim
	}
	return id < worst.id
}

// SearchFiltered scores cached vectors matching predicate against query using normalized float32 dot products.
func (v *VectorIndex) SearchFiltered(query []float64, limit int, predicate func(VectorEntry) bool) SearchResults {
	if v == nil || len(query) == 0 {
		return nil
	}

	qVec, qZero := normalizeFloat32(query)
	qLen := len(qVec)

	v.mu.RLock()
	bounded := limit > 0 && limit < len(v.entries)
	var worstHeap scoredHeap
	var scored []scoredEntry
	if bounded {
		worstHeap = make(scoredHeap, 0, limit)
		scored = worstHeap
	} else {
		scored = make([]scoredEntry, 0, len(v.entries))
	}
	for i := range v.entries {
		entry := &v.entries[i]
		if predicate != nil && !predicate(*entry) {
			continue
		}
		if len(entry.Vector) != qLen {
			continue
		}

		var sim float64
		if !qZero && !entry.ZeroNorm {
			dot := float64(dotProductFloat32(qVec, entry.Vector))
			if dot > 1.0 {
				dot = 1.0
			} else if dot < -1.0 {
				dot = -1.0
			}
			sim = dot
		}

		cand := scoredEntry{idx: i, id: entry.ID, sim: sim}
		if bounded {
			if len(worstHeap) < limit {
				worstHeap = append(worstHeap, cand)
				if len(worstHeap) == limit {
					heap.Init(&worstHeap)
				}
			} else if betterScored(cand.sim, cand.id, worstHeap[0]) {
				worstHeap[0] = cand
				heap.Fix(&worstHeap, 0)
			}
		} else {
			scored = append(scored, cand)
		}
	}
	if bounded {
		scored = worstHeap
	}

	if len(scored) == 0 {
		v.mu.RUnlock()
		return SearchResults{}
	}

	sort.Slice(scored, func(i, j int) bool {
		if scored[i].sim != scored[j].sim {
			return scored[i].sim > scored[j].sim
		}
		return scored[i].id < scored[j].id
	})

	if !bounded && limit > 0 && len(scored) > limit {
		scored = scored[:limit]
	}

	results := make(SearchResults, len(scored))
	for i, s := range scored {
		entry := &v.entries[s.idx]
		results[i] = SearchResult{
			ID:          entry.ID,
			Content:     entry.Content,
			Similarity:  s.sim,
			VectorScore: s.sim,
			Metadata:    cloneMetadata(entry.Metadata),
		}
	}
	v.mu.RUnlock()

	return results
}

// SyncFromSQLite reloads the embeddings table only when the table's row count or
// max timestamp changes, or when the index has been invalidated.
// It returns true if a reload occurred.
func (v *VectorIndex) SyncFromSQLite(ctx context.Context, db *sql.DB) (bool, error) {
	return v.SyncSQLiteTable(ctx, db, "embeddings", loadEmbeddingsTable)
}

// SyncSQLiteTable synchronizes the index with an arbitrary SQLite table using a
// lightweight aggregate watermark query (row count + max updated_at/created_at/source_mod_time).
// loadFn is only invoked when the watermark changed or the index was invalidated.
func (v *VectorIndex) SyncSQLiteTable(
	ctx context.Context,
	db *sql.DB,
	tableName string,
	loadFn func(ctx context.Context, db *sql.DB) ([]RawVectorEntry, error),
) (bool, error) {
	if v == nil {
		return false, fmt.Errorf("vector index not initialized")
	}
	if db == nil {
		return false, fmt.Errorf("database connection required for sync")
	}
	if !isSafeSQLIdentifier(tableName) {
		return false, fmt.Errorf("invalid table name %q", tableName)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	spec, err := v.getWatermarkSpec(ctx, db, tableName)
	if err != nil {
		return false, fmt.Errorf("inspect table %s watermark: %w", tableName, err)
	}

	current, err := queryTableWatermark(ctx, db, spec)
	if err != nil {
		return false, fmt.Errorf("query table %s watermark: %w", tableName, err)
	}

	v.mu.RLock()
	upToDate := v.loaded && !v.dirty && v.watermark == current
	v.mu.RUnlock()
	if upToDate {
		return false, nil
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	// Re-check under write lock to avoid redundant concurrent reloads.
	if v.loaded && !v.dirty && v.watermark == current {
		return false, nil
	}

	// Re-read watermark after acquiring lock to ensure our snapshot matches the loaded rows.
	latest, err := queryTableWatermark(ctx, db, spec)
	if err != nil {
		return false, fmt.Errorf("re-query table %s watermark: %w", tableName, err)
	}

	raw, err := loadFn(ctx, db)
	if err != nil {
		return false, err
	}

	entries, byID := buildNormalizedEntries(raw)
	v.entries = entries
	v.byID = byID
	v.watermark = latest
	v.loaded = true
	v.dirty = false
	v.reloadCount.Add(1)
	return true, nil
}

func (v *VectorIndex) getWatermarkSpec(ctx context.Context, db *sql.DB, tableName string) (watermarkSpec, error) {
	v.mu.RLock()
	if spec, ok := v.tableSpecs[tableName]; ok {
		v.mu.RUnlock()
		return spec, nil
	}
	v.mu.RUnlock()

	spec, err := inspectTableWatermarkSpec(ctx, db, tableName)
	if err != nil {
		return watermarkSpec{}, err
	}

	v.mu.Lock()
	if v.tableSpecs == nil {
		v.tableSpecs = make(map[string]watermarkSpec)
	}
	v.tableSpecs[tableName] = spec
	v.mu.Unlock()
	return spec, nil
}

func inspectTableWatermarkSpec(ctx context.Context, db *sql.DB, tableName string) (watermarkSpec, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", tableName))
	if err != nil {
		return watermarkSpec{}, err
	}
	defer rows.Close()

	var spec watermarkSpec
	var colCount int
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return watermarkSpec{}, err
		}
		colCount++
		lowerName := strings.ToLower(name)
		lowerType := strings.ToLower(colType)
		switch lowerName {
		case "updated_at":
			spec.hasUpdatedAt = true
		case "created_at":
			spec.hasCreatedAt = true
		case "source_mod_time":
			spec.hasSourceModTime = true
		case "id":
			if strings.Contains(lowerType, "int") {
				spec.hasNumericID = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return watermarkSpec{}, err
	}
	if colCount == 0 {
		return watermarkSpec{}, fmt.Errorf("table %s does not exist", tableName)
	}

	selectCols := []string{"COUNT(*)"}
	if spec.hasUpdatedAt {
		selectCols = append(selectCols, "COALESCE(CAST(MAX(updated_at) AS TEXT), '')")
	} else {
		selectCols = append(selectCols, "''")
	}
	if spec.hasCreatedAt {
		selectCols = append(selectCols, "COALESCE(CAST(MAX(created_at) AS TEXT), '')")
	} else {
		selectCols = append(selectCols, "''")
	}
	if spec.hasSourceModTime {
		selectCols = append(selectCols, "COALESCE(CAST(MAX(source_mod_time) AS TEXT), '')")
	} else {
		selectCols = append(selectCols, "''")
	}
	if spec.hasNumericID {
		selectCols = append(selectCols, "COALESCE(MAX(id), 0)")
	} else {
		selectCols = append(selectCols, "0")
	}

	spec.query = fmt.Sprintf("SELECT %s FROM %s", strings.Join(selectCols, ", "), tableName)
	return spec, nil
}

func queryTableWatermark(ctx context.Context, db *sql.DB, spec watermarkSpec) (tableWatermark, error) {
	var wm tableWatermark
	err := db.QueryRowContext(ctx, spec.query).Scan(
		&wm.rowCount,
		&wm.maxUpdatedAt,
		&wm.maxCreatedAt,
		&wm.maxSourceMod,
		&wm.maxNumericID,
	)
	if err != nil {
		return tableWatermark{}, err
	}
	return wm, nil
}

func loadEmbeddingsTable(ctx context.Context, db *sql.DB) ([]RawVectorEntry, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT file_path, content, embedding, metadata
		FROM embeddings
	`)
	if err != nil {
		return nil, fmt.Errorf("failed to query embeddings: %w", err)
	}
	defer rows.Close()

	var entries []RawVectorEntry
	for rows.Next() {
		var filePath, content string
		var embeddingBytes []byte
		var metadata sql.NullString

		if err := rows.Scan(&filePath, &content, &embeddingBytes, &metadata); err != nil {
			continue
		}

		embedding, err := deserializeEmbedding(embeddingBytes)
		if err != nil {
			continue
		}

		meta := parseMetadata(metadata.String)
		if meta["file"] == "" {
			meta["file"] = normalizeDisplayPath(filePath)
		}

		entries = append(entries, RawVectorEntry{
			ID:        filePath,
			Content:   content,
			Embedding: embedding,
			Metadata:  meta,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

func buildNormalizedEntries(raw []RawVectorEntry) ([]VectorEntry, map[string]int) {
	entries := make([]VectorEntry, 0, len(raw))
	byID := make(map[string]int, len(raw))
	for _, item := range raw {
		if item.ID == "" {
			continue
		}
		vec, zeroNorm := normalizeFloat32(item.Embedding)
		entry := VectorEntry{
			ID:       item.ID,
			Content:  item.Content,
			Vector:   vec,
			ZeroNorm: zeroNorm,
			Metadata: cloneMetadata(item.Metadata),
		}
		if idx, exists := byID[item.ID]; exists {
			entries[idx] = entry
		} else {
			byID[item.ID] = len(entries)
			entries = append(entries, entry)
		}
	}
	return entries, byID
}

// normalizeFloat32 converts a float64 vector to an L2-normalized float32 unit vector.
// The boolean return value is true when the input vector has zero (or non-finite) norm.
func normalizeFloat32(vec []float64) ([]float32, bool) {
	if len(vec) == 0 {
		return nil, true
	}

	var sumSq float64
	for _, v := range vec {
		sumSq += v * v
	}
	norm := math.Sqrt(sumSq)
	out := make([]float32, len(vec))
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return out, true
	}

	invNorm := 1.0 / norm
	for i, v := range vec {
		out[i] = float32(v * invNorm)
	}
	return out, false
}

// dotProductFloat32 computes the inner product of two equal-length float32 slices.
func dotProductFloat32(a, b []float32) float32 {
	n := len(a)
	var sum0, sum1, sum2, sum3 float32
	i := 0
	for ; i+3 < n; i += 4 {
		sum0 += a[i] * b[i]
		sum1 += a[i+1] * b[i+1]
		sum2 += a[i+2] * b[i+2]
		sum3 += a[i+3] * b[i+3]
	}
	sum := (sum0 + sum1) + (sum2 + sum3)
	for ; i < n; i++ {
		sum += a[i] * b[i]
	}
	return sum
}

func cloneMetadata(src map[string]string) map[string]string {
	if len(src) == 0 {
		return make(map[string]string)
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func isSafeSQLIdentifier(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		ch := name[i]
		isLetter := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_'
		isDigit := ch >= '0' && ch <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}
