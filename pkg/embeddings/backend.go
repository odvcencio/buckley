package embeddings

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// VectorDocument represents an indexed document and its dense embedding vector.
type VectorDocument struct {
	ID        string
	Content   string
	Embedding []float64
	Metadata  map[string]string
}

// VectorBackend defines the storage and similarity-search port for vector backends.
type VectorBackend interface {
	Upsert(ctx context.Context, doc VectorDocument) error
	Search(ctx context.Context, query []float64, topK int) (SearchResults, error)
	Delete(ctx context.Context, id string) error
	Close() error
}

// PostgresIndexType selects the pgvector / VectorChord index access method.
type PostgresIndexType string

const (
	// PostgresIndexVChordRQ creates a VectorChord residual-quantization index (USING vchordrq).
	PostgresIndexVChordRQ PostgresIndexType = "vchordrq"
	// PostgresIndexHNSW creates a pgvector HNSW index (USING hnsw).
	PostgresIndexHNSW PostgresIndexType = "hnsw"

	// DefaultPostgresTableName is the default vector table name for PostgresVectorBackend.
	DefaultPostgresTableName = "embeddings_vectors"
	// DefaultPostgresDimensions is the default vector dimensionality (text-embedding-3-small).
	DefaultPostgresDimensions = 1536
	// DefaultPostgresIndexType defaults to VectorChord residual quantization.
	DefaultPostgresIndexType = PostgresIndexVChordRQ
	// DefaultHNSWM is the default HNSW max connections per layer when explicitly configuring HNSW options.
	DefaultHNSWM = 16
	// DefaultHNSWEfConstruction is the default HNSW graph build width when explicitly configuring HNSW options.
	DefaultHNSWEfConstruction = 64
)

// PostgresVectorConfig configures a PostgresVectorBackend.
type PostgresVectorConfig struct {
	TableName          string            `yaml:"table_name"`
	Dimensions         int               `yaml:"dimensions"`
	IndexType          PostgresIndexType `yaml:"index_type"`
	IndexName          string            `yaml:"index_name,omitempty"`
	Lists              int               `yaml:"lists,omitempty"`
	HNSWM              int               `yaml:"hnsw_m,omitempty"`
	HNSWEfConstruction int               `yaml:"hnsw_ef_construction,omitempty"`
}

// PostgresVectorBackend implements VectorBackend over database/sql using
// pgvector / VectorChord cosine-distance queries (<=>) and vector_cosine_ops indexes.
type PostgresVectorBackend struct {
	db  *sql.DB
	cfg PostgresVectorConfig
}

var _ VectorBackend = (*PostgresVectorBackend)(nil)

// NewPostgresVectorBackend constructs a PostgresVectorBackend backed by db.
func NewPostgresVectorBackend(db *sql.DB, cfg PostgresVectorConfig) (*PostgresVectorBackend, error) {
	if db == nil {
		return nil, fmt.Errorf("postgres vector backend: database handle is required")
	}

	if cfg.TableName == "" {
		cfg.TableName = DefaultPostgresTableName
	}
	if !isSafeSQLIdentifier(cfg.TableName) {
		return nil, fmt.Errorf("postgres vector backend: invalid table name %q", cfg.TableName)
	}

	if cfg.Dimensions == 0 {
		cfg.Dimensions = DefaultPostgresDimensions
	}
	if cfg.Dimensions < 0 {
		return nil, fmt.Errorf("postgres vector backend: dimensions must be positive, got %d", cfg.Dimensions)
	}

	if cfg.IndexType == "" {
		cfg.IndexType = DefaultPostgresIndexType
	}
	switch cfg.IndexType {
	case PostgresIndexVChordRQ, PostgresIndexHNSW:
	default:
		return nil, fmt.Errorf("postgres vector backend: unsupported index type %q", cfg.IndexType)
	}

	if cfg.IndexName == "" {
		cfg.IndexName = fmt.Sprintf("idx_%s_embedding_%s", cfg.TableName, cfg.IndexType)
	}
	if !isSafeSQLIdentifier(cfg.IndexName) {
		return nil, fmt.Errorf("postgres vector backend: invalid index name %q", cfg.IndexName)
	}

	return &PostgresVectorBackend{
		db:  db,
		cfg: cfg,
	}, nil
}

// TableDDL returns the CREATE TABLE statement for storing vector documents.
func (b *PostgresVectorBackend) TableDDL() string {
	return fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
	id TEXT PRIMARY KEY,
	content TEXT NOT NULL,
	embedding vector(%d) NOT NULL,
	metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
	updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
)`, b.cfg.TableName, b.cfg.Dimensions)
}

// IndexDDL returns the CREATE INDEX statement for the configured VectorChord (vchordrq)
// or pgvector (hnsw) cosine-distance index.
func (b *PostgresVectorBackend) IndexDDL() string {
	base := fmt.Sprintf(
		"CREATE INDEX IF NOT EXISTS %s ON %s USING %s (embedding vector_cosine_ops)",
		b.cfg.IndexName,
		b.cfg.TableName,
		b.cfg.IndexType,
	)

	switch b.cfg.IndexType {
	case PostgresIndexVChordRQ:
		if b.cfg.Lists > 0 {
			return fmt.Sprintf(
				"%s WITH (options = $$residual_quantization = true\n[build.internal]\nlists = [%d]$$)",
				base,
				b.cfg.Lists,
			)
		}
		return base
	case PostgresIndexHNSW:
		if b.cfg.HNSWM > 0 || b.cfg.HNSWEfConstruction > 0 {
			m := b.cfg.HNSWM
			if m <= 0 {
				m = DefaultHNSWM
			}
			ef := b.cfg.HNSWEfConstruction
			if ef <= 0 {
				ef = DefaultHNSWEfConstruction
			}
			return fmt.Sprintf("%s WITH (m = %d, ef_construction = %d)", base, m, ef)
		}
		return base
	default:
		return base
	}
}

// SchemaDDL returns the table and index DDL statements in execution order.
func (b *PostgresVectorBackend) SchemaDDL() []string {
	return []string{b.TableDDL(), b.IndexDDL()}
}

// EnsureSchema executes the table and index DDL statements against Postgres.
func (b *PostgresVectorBackend) EnsureSchema(ctx context.Context) error {
	if b == nil || b.db == nil {
		return fmt.Errorf("postgres vector backend not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for _, stmt := range b.SchemaDDL() {
		if _, err := b.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("postgres ensure schema: %w", err)
		}
	}
	return nil
}

// Upsert inserts or updates a vector document in Postgres.
func (b *PostgresVectorBackend) Upsert(ctx context.Context, doc VectorDocument) error {
	if b == nil || b.db == nil {
		return fmt.Errorf("postgres vector backend not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if doc.ID == "" {
		return fmt.Errorf("postgres vector upsert: document ID is required")
	}
	if b.cfg.Dimensions > 0 && len(doc.Embedding) != b.cfg.Dimensions {
		return fmt.Errorf("postgres vector upsert: embedding dimension mismatch: got %d, want %d", len(doc.Embedding), b.cfg.Dimensions)
	}

	vecLiteral, err := FormatPGVector(doc.Embedding)
	if err != nil {
		return fmt.Errorf("postgres vector upsert: %w", err)
	}

	meta := doc.Metadata
	if meta == nil {
		meta = map[string]string{}
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("postgres vector upsert: marshal metadata: %w", err)
	}

	query := fmt.Sprintf(`INSERT INTO %s (id, content, embedding, metadata, updated_at)
VALUES ($1, $2, $3::vector, $4::jsonb, NOW())
ON CONFLICT (id) DO UPDATE SET
	content = EXCLUDED.content,
	embedding = EXCLUDED.embedding,
	metadata = EXCLUDED.metadata,
	updated_at = NOW()`, b.cfg.TableName)

	if _, err := b.db.ExecContext(ctx, query, doc.ID, doc.Content, vecLiteral, string(metaBytes)); err != nil {
		return fmt.Errorf("postgres vector upsert %s: %w", doc.ID, err)
	}
	return nil
}

// Search retrieves up to topK nearest neighbors ordered by pgvector/VectorChord
// cosine distance (ORDER BY embedding <=> $1 LIMIT $2).
func (b *PostgresVectorBackend) Search(ctx context.Context, query []float64, topK int) (SearchResults, error) {
	if b == nil || b.db == nil {
		return nil, fmt.Errorf("postgres vector backend not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if topK <= 0 {
		return SearchResults{}, nil
	}
	if b.cfg.Dimensions > 0 && len(query) != b.cfg.Dimensions {
		return nil, fmt.Errorf("postgres vector search: query dimension mismatch: got %d, want %d", len(query), b.cfg.Dimensions)
	}

	vecLiteral, err := FormatPGVector(query)
	if err != nil {
		return nil, fmt.Errorf("postgres vector search: %w", err)
	}

	sqlQuery := fmt.Sprintf(
		`SELECT id, content, metadata, 1 - (embedding <=> $1) AS similarity FROM %s ORDER BY embedding <=> $1 LIMIT $2`,
		b.cfg.TableName,
	)

	rows, err := b.db.QueryContext(ctx, sqlQuery, vecLiteral, topK)
	if err != nil {
		return nil, fmt.Errorf("postgres vector search: %w", err)
	}
	defer rows.Close()

	results := make(SearchResults, 0, topK)
	for rows.Next() {
		var id, content string
		var metadata sql.NullString
		var similarity float64
		if err := rows.Scan(&id, &content, &metadata, &similarity); err != nil {
			return nil, fmt.Errorf("postgres vector search scan: %w", err)
		}
		results = append(results, SearchResult{
			ID:          id,
			Content:     content,
			Similarity:  similarity,
			VectorScore: similarity,
			Metadata:    parseMetadata(metadata.String),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres vector search rows: %w", err)
	}
	return results, nil
}

// Delete removes a vector document by ID.
func (b *PostgresVectorBackend) Delete(ctx context.Context, id string) error {
	if b == nil || b.db == nil {
		return fmt.Errorf("postgres vector backend not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if id == "" {
		return fmt.Errorf("postgres vector delete: document ID is required")
	}

	query := fmt.Sprintf(`DELETE FROM %s WHERE id = $1`, b.cfg.TableName)
	if _, err := b.db.ExecContext(ctx, query, id); err != nil {
		return fmt.Errorf("postgres vector delete %s: %w", id, err)
	}
	return nil
}

// Close closes the underlying database handle.
func (b *PostgresVectorBackend) Close() error {
	if b == nil || b.db == nil {
		return nil
	}
	return b.db.Close()
}

// FormatPGVector encodes a float64 slice into pgvector / VectorChord text format: [v1,v2,...].
func FormatPGVector(vec []float64) (string, error) {
	if len(vec) == 0 {
		return "", fmt.Errorf("vector must not be empty")
	}
	var sb strings.Builder
	sb.Grow(len(vec)*10 + 2)
	sb.WriteByte('[')
	for i, v := range vec {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "", fmt.Errorf("vector contains non-finite value at index %d", i)
		}
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(strconv.FormatFloat(v, 'g', -1, 64))
	}
	sb.WriteByte(']')
	return sb.String(), nil
}
