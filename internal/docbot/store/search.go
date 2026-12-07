package store

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// ChunkHit represents a ranked document chunk returned by PostgreSQL tsvector search.
type ChunkHit struct {
	DocumentID int64   `json:"document_id"`
	DocTitle   string  `json:"doc_title"`
	Filename   string  `json:"filename"`
	ChunkIndex int     `json:"chunk_index"`
	PageStart  int     `json:"page_start"`
	PageEnd    int     `json:"page_end"`
	Heading    string  `json:"heading"`
	Content    string  `json:"content"`
	Score      float64 `json:"score"`
}

var queryStopwords = map[string]struct{}{
	"apa": {}, "apakah": {}, "bagaimana": {}, "kenapa": {}, "mengapa": {}, "siapa": {},
	"dimana": {}, "kapan": {}, "berapa": {}, "yang": {}, "dan": {}, "atau": {}, "di": {},
	"ke": {}, "dari": {}, "pada": {}, "untuk": {}, "dengan": {}, "dalam": {}, "tentang": {},
	"soal": {}, "materi": {}, "tolong": {}, "jelaskan": {}, "jelasin": {}, "coba": {},
	"dong": {}, "sih": {}, "nih": {}, "ya": {}, "itu": {}, "ini": {}, "adalah": {},
	"bisa": {}, "ada": {}, "diatas": {}, "dibawah": {}, "sebutkan": {}, "cari": {},
	"the": {}, "is": {}, "are": {}, "what": {}, "how": {}, "why": {}, "about": {}, "explain": {},
}

// SearchChunks queries PostgreSQL GIN tsvector index globally across all ready documents.
func (s *Store) SearchChunks(ctx context.Context, query string, topK int) ([]ChunkHit, error) {
	return s.SearchChunksForOwner(ctx, 0, query, topK)
}

// SearchChunksForOwner queries PostgreSQL GIN tsvector index scoped to ownerUserID (or global if 0).
func (s *Store) SearchChunksForOwner(ctx context.Context, ownerUserID int64, query string, topK int) ([]ChunkHit, error) {
	if topK <= 0 {
		topK = 5
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}

	// 1. Primary: websearch_to_tsquery('simple', query)
	hits, err := s.runFTSQuery(ctx, ownerUserID, `websearch_to_tsquery('simple', $2)`, q, topK)
	if err != nil {
		return nil, err
	}
	if len(hits) >= topK {
		return hits, nil
	}

	// 2. Fallback: OR-joined normalized tokens so natural speech queries still match
	orQuery := buildORTsQuery(q)
	if orQuery == "" {
		return hits, nil
	}

	fallbackHits, err := s.runFTSQuery(ctx, ownerUserID, `to_tsquery('simple', $2)`, orQuery, topK)
	if err != nil {
		if len(hits) > 0 {
			return hits, nil
		}
		return nil, err
	}

	seen := make(map[string]struct{}, len(hits))
	merged := make([]ChunkHit, 0, topK)
	for _, h := range hits {
		key := fmt.Sprintf("%d:%d", h.DocumentID, h.ChunkIndex)
		seen[key] = struct{}{}
		merged = append(merged, h)
	}
	for _, h := range fallbackHits {
		if len(merged) >= topK {
			break
		}
		key := fmt.Sprintf("%d:%d", h.DocumentID, h.ChunkIndex)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		merged = append(merged, h)
	}
	return merged, nil
}

// SearchHybridForOwner combines tsvector FTS and pgvector cosine similarity using Reciprocal Rank Fusion (RRF).
// Falls back cleanly to tsvector FTS if pgvector is unavailable or queryVec is empty.
func (s *Store) SearchHybridForOwner(ctx context.Context, ownerUserID int64, query string, queryVec []float32, topK int) ([]ChunkHit, error) {
	if topK <= 0 {
		topK = 5
	}
	if !s.hasVector || len(queryVec) == 0 {
		return s.SearchChunksForOwner(ctx, ownerUserID, query, topK)
	}

	candLimit := topK * 3
	if candLimit < 12 {
		candLimit = 12
	}

	ftsHits, ftsErr := s.SearchChunksForOwner(ctx, ownerUserID, query, candLimit)
	vecHits, vecErr := s.runVectorQuery(ctx, ownerUserID, queryVec, candLimit)
	if vecErr != nil {
		if ftsErr == nil {
			if len(ftsHits) > topK {
				return ftsHits[:topK], nil
			}
			return ftsHits, nil
		}
		return nil, vecErr
	}
	if ftsErr != nil && len(vecHits) > 0 {
		if len(vecHits) > topK {
			return vecHits[:topK], nil
		}
		return vecHits, nil
	}

	return fuseRRF(ftsHits, vecHits, topK), nil
}

func (s *Store) runVectorQuery(ctx context.Context, ownerUserID int64, queryVec []float32, limit int) ([]ChunkHit, error) {
	vecStr := formatVectorLiteral(queryVec)
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, d.title, d.filename, c.chunk_index, c.page_start, c.page_end, c.heading, c.content,
		       (1.0 - (c.embedding <=> $2::vector))::float8 AS score
		FROM docbot_document_chunks c
		JOIN docbot_documents d ON d.id = c.document_id
		WHERE d.status = 'ready'
		  AND ($1::bigint = 0 OR d.owner_user_id = $1)
		  AND c.embedding IS NOT NULL
		ORDER BY c.embedding <=> $2::vector ASC
		LIMIT $3
	`, ownerUserID, vecStr, limit)
	if err != nil {
		return nil, fmt.Errorf("query pgvector gagal: %w", err)
	}
	defer rows.Close()

	var hits []ChunkHit
	for rows.Next() {
		var h ChunkHit
		if err := rows.Scan(
			&h.DocumentID, &h.DocTitle, &h.Filename, &h.ChunkIndex,
			&h.PageStart, &h.PageEnd, &h.Heading, &h.Content, &h.Score,
		); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

func fuseRRF(ftsHits, vecHits []ChunkHit, topK int) []ChunkHit {
	const rrfK = 60.0
	type ranked struct {
		hit   ChunkHit
		score float64
	}

	byKey := make(map[string]*ranked, len(ftsHits)+len(vecHits))
	addList := func(list []ChunkHit) {
		for idx, h := range list {
			key := fmt.Sprintf("%d:%d", h.DocumentID, h.ChunkIndex)
			rrf := 1.0 / (rrfK + float64(idx+1))
			if cur, ok := byKey[key]; ok {
				cur.score += rrf
			} else {
				cp := h
				byKey[key] = &ranked{hit: cp, score: rrf}
			}
		}
	}

	addList(ftsHits)
	addList(vecHits)

	merged := make([]ranked, 0, len(byKey))
	for _, item := range byKey {
		item.hit.Score = item.score
		merged = append(merged, *item)
	}
	sort.Slice(merged, func(i, j int) bool {
		if merged[i].score != merged[j].score {
			return merged[i].score > merged[j].score
		}
		if merged[i].hit.DocumentID != merged[j].hit.DocumentID {
			return merged[i].hit.DocumentID > merged[j].hit.DocumentID
		}
		return merged[i].hit.ChunkIndex < merged[j].hit.ChunkIndex
	})

	if len(merged) > topK {
		merged = merged[:topK]
	}
	out := make([]ChunkHit, len(merged))
	for i := range merged {
		out[i] = merged[i].hit
	}
	return out
}

// GetDocumentSample returns the first N chunks globally (useful for "apa isi dokumen ini?").
func (s *Store) GetDocumentSample(ctx context.Context, docID int64, limit int) ([]ChunkHit, error) {
	return s.GetDocumentSampleForOwner(ctx, 0, docID, limit)
}

// GetDocumentSampleForOwner returns the first N chunks scoped to ownerUserID (or global if 0).
func (s *Store) GetDocumentSampleForOwner(ctx context.Context, ownerUserID, docID int64, limit int) ([]ChunkHit, error) {
	if limit <= 0 {
		limit = 4
	}
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, d.title, d.filename, c.chunk_index, c.page_start, c.page_end, c.heading, c.content, 1.0::float8
		FROM docbot_document_chunks c
		JOIN docbot_documents d ON d.id = c.document_id
		WHERE d.status = 'ready'
		  AND ($1::bigint = 0 OR d.owner_user_id = $1)
		  AND ($2::bigint = 0 OR d.id = $2)
		ORDER BY d.id DESC, c.chunk_index ASC
		LIMIT $3
	`, ownerUserID, docID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ChunkHit
	for rows.Next() {
		var h ChunkHit
		if err := rows.Scan(
			&h.DocumentID, &h.DocTitle, &h.Filename, &h.ChunkIndex,
			&h.PageStart, &h.PageEnd, &h.Heading, &h.Content, &h.Score,
		); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Store) runFTSQuery(ctx context.Context, ownerUserID int64, tsExpr, arg string, limit int) ([]ChunkHit, error) {
	sql := fmt.Sprintf(`
		WITH q AS (SELECT %s AS tsq)
		SELECT d.id, d.title, d.filename, c.chunk_index, c.page_start, c.page_end, c.heading, c.content,
		       ts_rank_cd(c.tsv, q.tsq)::float8 AS score
		FROM docbot_document_chunks c
		JOIN docbot_documents d ON d.id = c.document_id
		CROSS JOIN q
		WHERE d.status = 'ready'
		  AND ($1::bigint = 0 OR d.owner_user_id = $1)
		  AND q.tsq <> ''::tsquery
		  AND c.tsv @@ q.tsq
		ORDER BY score DESC, c.document_id DESC, c.chunk_index ASC
		LIMIT $3
	`, tsExpr)

	rows, err := s.pool.Query(ctx, sql, ownerUserID, arg, limit)
	if err != nil {
		return nil, fmt.Errorf("query tsvector gagal: %w", err)
	}
	defer rows.Close()

	var hits []ChunkHit
	for rows.Next() {
		var h ChunkHit
		if err := rows.Scan(
			&h.DocumentID, &h.DocTitle, &h.Filename, &h.ChunkIndex,
			&h.PageStart, &h.PageEnd, &h.Heading, &h.Content, &h.Score,
		); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

func buildORTsQuery(raw string) string {
	tokens := strings.FieldsFunc(strings.ToLower(raw), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	seen := make(map[string]struct{}, len(tokens))
	var kept []string
	for _, tok := range tokens {
		if len(tok) < 2 {
			continue
		}
		if _, skip := queryStopwords[tok]; skip {
			continue
		}
		if _, dup := seen[tok]; dup {
			continue
		}
		seen[tok] = struct{}{}
		kept = append(kept, tok+":*")
		if len(kept) >= 8 {
			break
		}
	}
	if len(kept) == 0 {
		for _, tok := range tokens {
			if tok == "" {
				continue
			}
			if _, dup := seen[tok]; dup {
				continue
			}
			seen[tok] = struct{}{}
			kept = append(kept, tok+":*")
			if len(kept) >= 6 {
				break
			}
		}
	}
	return strings.Join(kept, " | ")
}
