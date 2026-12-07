package store

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	StatusProcessing = "processing"
	StatusReady      = "ready"
	StatusFailed     = "failed"
)

// DocumentRecord represents a stored document metadata entry.
type DocumentRecord struct {
	ID              int64
	SHA256          string
	PipelineVersion string
	Title           string
	Filename        string
	MimeType        string
	TotalPages      int
	RouteSummary    string
	Status          string
	FullMarkdown    string
	ErrorMsg        string
	ChunkCount      int
	CreatedAt       time.Time
}

// ChunkInput represents a Markdown chunk ready for persistence.
type ChunkInput struct {
	ChunkIndex int
	PageStart  int
	PageEnd    int
	Heading    string
	Content    string
	Embedding  []float32
}

// Store encapsulates PostgreSQL access for documents, tsvector chunks, and optional pgvector embeddings.
type Store struct {
	pool      *pgxpool.Pool
	hasVector bool
}

// New connects to PostgreSQL (auto-configuring SimpleProtocol for Supabase Transaction Pooler)
// and ensures the docbot schema + pgvector (when available) exist.
func New(ctx context.Context, databaseURL string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL gagal: %w", err)
	}
	cfg.MaxConns = 8

	// Supabase Transaction Pooler (:6543 / pooler.supabase.com) does not share prepared statements
	// across transactions; switch pgx to SimpleProtocol automatically.
	hostLower := strings.ToLower(cfg.ConnConfig.Host)
	if cfg.ConnConfig.Port == 6543 || strings.Contains(hostLower, "pooler.supabase.com") {
		if cfg.ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeSimpleProtocol {
			cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
			log.Printf("[DocBotDB] Pooler terdeteksi (%s:%d) -> mengaktifkan pgx SimpleProtocol", cfg.ConnConfig.Host, cfg.ConnConfig.Port)
		}
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("buat pool PostgreSQL gagal: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping PostgreSQL gagal: %w", err)
	}

	s := &Store{pool: pool}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return s, nil
}

// HasVector reports whether pgvector extension & embedding column are active on this database.
func (s *Store) HasVector() bool {
	return s != nil && s.hasVector
}

// Close closes the underlying connection pool.
func (s *Store) Close() {
	if s != nil && s.pool != nil {
		s.pool.Close()
	}
}

func (s *Store) migrate(ctx context.Context) error {
	const ddl = `
CREATE TABLE IF NOT EXISTS docbot_documents (
	id BIGSERIAL PRIMARY KEY,
	owner_user_id BIGINT NOT NULL DEFAULT 0,
	sha256 TEXT NOT NULL,
	pipeline_version TEXT NOT NULL,
	title TEXT NOT NULL,
	filename TEXT NOT NULL,
	mime_type TEXT NOT NULL,
	total_pages INT NOT NULL DEFAULT 0,
	route_summary TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'processing',
	full_markdown TEXT NOT NULL DEFAULT '',
	error_msg TEXT NOT NULL DEFAULT '',
	created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
	updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE docbot_documents ADD COLUMN IF NOT EXISTS owner_user_id BIGINT NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_docbot_docs_owner ON docbot_documents (owner_user_id, id DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_docbot_docs_owner_sha ON docbot_documents (owner_user_id, sha256, pipeline_version);
CREATE INDEX IF NOT EXISTS idx_docbot_docs_sha_status ON docbot_documents (sha256, pipeline_version, status);

CREATE TABLE IF NOT EXISTS docbot_document_chunks (
	id BIGSERIAL PRIMARY KEY,
	document_id BIGINT NOT NULL REFERENCES docbot_documents(id) ON DELETE CASCADE,
	chunk_index INT NOT NULL,
	page_start INT NOT NULL DEFAULT 1,
	page_end INT NOT NULL DEFAULT 1,
	heading TEXT NOT NULL DEFAULT '',
	content TEXT NOT NULL,
	tsv tsvector GENERATED ALWAYS AS (
		setweight(to_tsvector('simple', coalesce(heading, '')), 'A') ||
		setweight(to_tsvector('simple', coalesce(content, '')), 'B')
	) STORED
);

CREATE INDEX IF NOT EXISTS idx_docbot_chunks_tsv ON docbot_document_chunks USING GIN (tsv);
CREATE INDEX IF NOT EXISTS idx_docbot_chunks_doc ON docbot_document_chunks (document_id, chunk_index);
`
	if _, err := s.pool.Exec(ctx, ddl); err != nil {
		return fmt.Errorf("migrasi tabel docbot gagal: %w", err)
	}

	// Enable pgvector + HNSW index automatically if available (e.g. Supabase / Railway pgvector)
	var vectorAvail bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_available_extensions WHERE name = 'vector')`).Scan(&vectorAvail); err == nil && vectorAvail {
		const vecDDL = `
CREATE EXTENSION IF NOT EXISTS vector;
ALTER TABLE docbot_document_chunks ADD COLUMN IF NOT EXISTS embedding vector(768);
CREATE INDEX IF NOT EXISTS idx_docbot_chunks_embedding_hnsw ON docbot_document_chunks USING hnsw (embedding vector_cosine_ops);
`
		if _, err := s.pool.Exec(ctx, vecDDL); err != nil {
			log.Printf("[DocBotDB] Peringatan migrasi pgvector gagal (lanjut mode tsvector saja): %v", err)
		} else {
			s.hasVector = true
			log.Println("[DocBotDB] Ekstensi pgvector (768-dim HNSW) aktif!")
		}
	} else {
		log.Println("[DocBotDB] Ekstensi pgvector tidak tersedia, memakai mode tsvector FTS.")
	}
	return nil
}

// AcquireResult describes the state after attempting to claim a SHA-256 upload.
type AcquireResult struct {
	Owned    bool
	Existing *DocumentRecord
}

// TryAcquire claims processing ownership for (owner_user_id=0, sha256, version) or returns an existing record.
func (s *Store) TryAcquire(ctx context.Context, sha256Hex, version, title, filename, mimeType string) (*AcquireResult, error) {
	return s.TryAcquireForOwner(ctx, 0, sha256Hex, version, title, filename, mimeType)
}

// TryAcquireForOwner claims processing ownership for (ownerUserID, sha256, version) or returns an existing record.
func (s *Store) TryAcquireForOwner(ctx context.Context, ownerUserID int64, sha256Hex, version, title, filename, mimeType string) (*AcquireResult, error) {
	var newID int64
	err := s.pool.QueryRow(ctx, `
		INSERT INTO docbot_documents (owner_user_id, sha256, pipeline_version, title, filename, mime_type, status)
		VALUES ($1, $2, $3, $4, $5, $6, 'processing')
		ON CONFLICT (owner_user_id, sha256, pipeline_version) DO NOTHING
		RETURNING id
	`, ownerUserID, sha256Hex, version, title, filename, mimeType).Scan(&newID)
	if err == nil {
		return &AcquireResult{
			Owned: true,
			Existing: &DocumentRecord{
				ID:              newID,
				SHA256:          sha256Hex,
				PipelineVersion: version,
				Title:           title,
				Filename:        filename,
				MimeType:        mimeType,
				Status:          StatusProcessing,
			},
		}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("insert acquire docbot_documents gagal: %w", err)
	}

	// Row already exists; inspect its status.
	var rec DocumentRecord
	var updatedAt time.Time
	err = s.pool.QueryRow(ctx, `
		SELECT d.id, d.sha256, d.pipeline_version, d.title, d.filename, d.mime_type,
		       d.total_pages, d.route_summary, d.status, d.error_msg, d.created_at, d.updated_at,
		       (SELECT COUNT(*) FROM docbot_document_chunks c WHERE c.document_id = d.id) AS chunk_count
		FROM docbot_documents d
		WHERE d.owner_user_id = $1 AND d.sha256 = $2 AND d.pipeline_version = $3
	`, ownerUserID, sha256Hex, version).Scan(
		&rec.ID, &rec.SHA256, &rec.PipelineVersion, &rec.Title, &rec.Filename, &rec.MimeType,
		&rec.TotalPages, &rec.RouteSummary, &rec.Status, &rec.ErrorMsg, &rec.CreatedAt, &updatedAt,
		&rec.ChunkCount,
	)
	if err != nil {
		return nil, fmt.Errorf("ambil dokumen existing gagal: %w", err)
	}

	// Reclaim if previous attempt failed or hung in processing > 10 minutes.
	stale := rec.Status == StatusProcessing && time.Since(updatedAt) > 10*time.Minute
	if rec.Status == StatusFailed || stale {
		tag, err := s.pool.Exec(ctx, `
			UPDATE docbot_documents
			SET status = 'processing', title = $2, filename = $3, mime_type = $4, error_msg = '', updated_at = NOW()
			WHERE id = $1 AND (status = 'failed' OR (status = 'processing' AND updated_at < NOW() - INTERVAL '10 minutes'))
		`, rec.ID, title, filename, mimeType)
		if err != nil {
			return nil, fmt.Errorf("reclaim dokumen gagal: %w", err)
		}
		if tag.RowsAffected() == 1 {
			rec.Status = StatusProcessing
			rec.Title = title
			rec.Filename = filename
			return &AcquireResult{Owned: true, Existing: &rec}, nil
		}
	}

	return &AcquireResult{Owned: false, Existing: &rec}, nil
}

// SaveReady replaces document chunks and marks the document ready inside a transaction.
func (s *Store) SaveReady(ctx context.Context, docID int64, totalPages int, routeSummary, fullMarkdown string, chunks []ChunkInput) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `DELETE FROM docbot_document_chunks WHERE document_id = $1`, docID); err != nil {
		return fmt.Errorf("hapus chunk lama gagal: %w", err)
	}

	if len(chunks) > 0 {
		batch := &pgx.Batch{}
		for _, ch := range chunks {
			if s.hasVector && len(ch.Embedding) > 0 {
				vecStr := formatVectorLiteral(ch.Embedding)
				batch.Queue(`
					INSERT INTO docbot_document_chunks (document_id, chunk_index, page_start, page_end, heading, content, embedding)
					VALUES ($1, $2, $3, $4, $5, $6, $7::vector)
				`, docID, ch.ChunkIndex, ch.PageStart, ch.PageEnd, ch.Heading, ch.Content, vecStr)
			} else {
				batch.Queue(`
					INSERT INTO docbot_document_chunks (document_id, chunk_index, page_start, page_end, heading, content)
					VALUES ($1, $2, $3, $4, $5, $6)
				`, docID, ch.ChunkIndex, ch.PageStart, ch.PageEnd, ch.Heading, ch.Content)
			}
		}
		br := tx.SendBatch(ctx, batch)
		for range chunks {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return fmt.Errorf("insert chunk gagal: %w", err)
			}
		}
		if err := br.Close(); err != nil {
			return fmt.Errorf("tutup batch chunk gagal: %w", err)
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE docbot_documents
		SET total_pages = $2, route_summary = $3, full_markdown = $4, status = 'ready', error_msg = '', updated_at = NOW()
		WHERE id = $1
	`, docID, totalPages, routeSummary, fullMarkdown); err != nil {
		return fmt.Errorf("update status ready gagal: %w", err)
	}

	return tx.Commit(ctx)
}

// MarkFailed marks a document ingestion attempt as failed.
func (s *Store) MarkFailed(ctx context.Context, docID int64, errMsg string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE docbot_documents
		SET status = 'failed', error_msg = $2, updated_at = NOW()
		WHERE id = $1
	`, docID, errMsg)
	return err
}

// ListDocuments returns all documents ordered newest-first.
func (s *Store) ListDocuments(ctx context.Context) ([]DocumentRecord, error) {
	return s.ListDocumentsForOwner(ctx, 0)
}

// ListDocumentsForOwner returns documents scoped to ownerUserID (or all if ownerUserID == 0).
func (s *Store) ListDocumentsForOwner(ctx context.Context, ownerUserID int64) ([]DocumentRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, d.sha256, d.pipeline_version, d.title, d.filename, d.mime_type,
		       d.total_pages, d.route_summary, d.status, d.error_msg, d.created_at,
		       (SELECT COUNT(*) FROM docbot_document_chunks c WHERE c.document_id = d.id) AS chunk_count
		FROM docbot_documents d
		WHERE ($1::bigint = 0 OR d.owner_user_id = $1)
		ORDER BY d.id DESC
	`, ownerUserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DocumentRecord
	for rows.Next() {
		var r DocumentRecord
		if err := rows.Scan(
			&r.ID, &r.SHA256, &r.PipelineVersion, &r.Title, &r.Filename, &r.MimeType,
			&r.TotalPages, &r.RouteSummary, &r.Status, &r.ErrorMsg, &r.CreatedAt, &r.ChunkCount,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteDocument removes a document (and cascades its chunks) by ID.
func (s *Store) DeleteDocument(ctx context.Context, docID int64) (bool, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM docbot_documents WHERE id = $1`, docID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteDocumentForOwner removes a document only if it belongs to ownerUserID.
func (s *Store) DeleteDocumentForOwner(ctx context.Context, docID, ownerUserID int64) (bool, error) {
	if ownerUserID == 0 {
		return s.DeleteDocument(ctx, docID)
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM docbot_documents WHERE id = $1 AND owner_user_id = $2`, docID, ownerUserID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func formatVectorLiteral(vec []float32) string {
	var b strings.Builder
	b.Grow(len(vec)*10 + 2)
	b.WriteByte('[')
	for i, v := range vec {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(v), 'f', 6, 32))
	}
	b.WriteByte(']')
	return b.String()
}
