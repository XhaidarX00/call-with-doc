package ingest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"doc-bot-web/internal/docbot/store"
)

// ChunkEmbedder optionally generates vector embeddings for document chunks before persistence.
type ChunkEmbedder interface {
	EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error)
}

// ProcessResult summarizes an ingestion outcome for user feedback in Telegram DM.
type ProcessResult struct {
	DocumentID   int64
	Title        string
	TotalPages   int
	ChunkCount   int
	RouteSummary string
	CacheHit     bool
}

// Pipeline coordinates file validation, deduplication, Smart Routing, and Postgres storage.
type Pipeline struct {
	store           *store.Store
	extractor       *GeminiExtractor
	embedder        ChunkEmbedder
	pipelineVersion string
	maxPages        int
}

// NewPipeline creates a document ingestion pipeline.
func NewPipeline(st *store.Store, ext *GeminiExtractor, pipelineVersion string, maxPages int) *Pipeline {
	return &Pipeline{
		store:           st,
		extractor:       ext,
		pipelineVersion: pipelineVersion,
		maxPages:        maxPages,
	}
}

// SetEmbedder attaches an optional vector embedder for pgvector hybrid search.
func (p *Pipeline) SetEmbedder(emb ChunkEmbedder) {
	p.embedder = emb
}

// ProcessBytes ingests raw PDF or image bytes globally (ownerUserID=0).
func (p *Pipeline) ProcessBytes(ctx context.Context, title, filename string, data []byte) (*ProcessResult, error) {
	return p.ProcessBytesForOwner(ctx, 0, title, filename, data)
}

// ProcessBytesForOwner ingests raw PDF or image bytes scoped to ownerUserID.
func (p *Pipeline) ProcessBytesForOwner(ctx context.Context, ownerUserID int64, title, filename string, data []byte) (*ProcessResult, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("file kosong")
	}

	mimeType, err := detectSupportedMIME(filename, data)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(title) == "" {
		base := strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename))
		if base == "" {
			base = "Dokumen"
		}
		title = base
	}

	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])

	acq, err := p.store.TryAcquireForOwner(ctx, ownerUserID, shaHex, p.pipelineVersion, title, filename, mimeType)
	if err != nil {
		return nil, err
	}

	if !acq.Owned {
		if acq.Existing.Status == store.StatusReady {
			return &ProcessResult{
				DocumentID:   acq.Existing.ID,
				Title:        acq.Existing.Title,
				TotalPages:   acq.Existing.TotalPages,
				ChunkCount:   acq.Existing.ChunkCount,
				RouteSummary: acq.Existing.RouteSummary,
				CacheHit:     true,
			}, nil
		}
		// Another upload of the exact same file is currently processing; wait briefly for completion.
		return p.waitExisting(ctx, ownerUserID, shaHex)
	}

	docID := acq.Existing.ID
	res, err := p.executeOwned(ctx, docID, title, mimeType, data)
	if err != nil {
		_ = p.store.MarkFailed(context.Background(), docID, err.Error())
		return nil, err
	}
	return res, nil
}

func (p *Pipeline) waitExisting(ctx context.Context, ownerUserID int64, shaHex string) (*ProcessResult, error) {
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
		docs, err := p.store.ListDocumentsForOwner(ctx, ownerUserID)
		if err != nil {
			continue
		}
		for _, d := range docs {
			if d.SHA256 == shaHex && d.PipelineVersion == p.pipelineVersion {
				if d.Status == store.StatusReady {
					return &ProcessResult{
						DocumentID:   d.ID,
						Title:        d.Title,
						TotalPages:   d.TotalPages,
						ChunkCount:   d.ChunkCount,
						RouteSummary: d.RouteSummary,
						CacheHit:     true,
					}, nil
				}
				if d.Status == store.StatusFailed {
					return nil, fmt.Errorf("pemrosesan sebelumnya gagal: %s", d.ErrorMsg)
				}
			}
		}
	}
	return nil, fmt.Errorf("timeout menunggu dokumen duplikat selesai diproses")
}

func (p *Pipeline) executeOwned(ctx context.Context, docID int64, title, mimeType string, data []byte) (*ProcessResult, error) {
	var triaged []TriagedPage
	var err error
	if mimeType == "application/pdf" {
		triaged, err = TriagePDF(data, p.maxPages)
	} else {
		var page TriagedPage
		page, err = PrepareStandaloneImage(data, mimeType)
		if err == nil {
			triaged = []TriagedPage{page}
		}
	}
	if err != nil {
		return nil, err
	}

	// Group contiguous pages by route so page ordering stays exact.
	type segment struct {
		route PageRoute
		pages []TriagedPage
	}
	var segments []segment
	for _, tp := range triaged {
		if len(segments) == 0 || segments[len(segments)-1].route != tp.Route {
			segments = append(segments, segment{route: tp.Route, pages: []TriagedPage{tp}})
		} else {
			last := &segments[len(segments)-1]
			last.pages = append(last.pages, tp)
		}
	}

	pageMap := make(map[int]string, len(triaged))
	fastPages := 0
	visionPages := 0

	for _, seg := range segments {
		if seg.route == RouteFastText {
			fastPages += len(seg.pages)
			for _, batch := range batchFastTextPages(seg.pages, 1500) {
				md, err := p.extractor.CleanTextSegment(ctx, batch)
				if err != nil {
					// Graceful degradation: preserve raw normalized text if API fails
					for _, bp := range batch {
						pageMap[bp.PageNumber] = bp.RawText
					}
					continue
				}
				parsed := ParsePageMarkedMarkdown(md, batch)
				for _, pm := range parsed {
					pageMap[pm.PageNumber] = pm.Markdown
				}
				// Fill any missing pages in batch with raw text
				for _, bp := range batch {
					if strings.TrimSpace(pageMap[bp.PageNumber]) == "" {
						pageMap[bp.PageNumber] = bp.RawText
					}
				}
			}
			continue
		}

		// Vision Path: send max 2 textbook/note pages per call to preserve small math notation legibility
		visionPages += len(seg.pages)
		for i := 0; i < len(seg.pages); i += 2 {
			end := i + 2
			if end > len(seg.pages) {
				end = len(seg.pages)
			}
			batch := seg.pages[i:end]
			resPages, err := p.extractor.ExtractVisionBatch(ctx, batch)
			if err != nil {
				return nil, fmt.Errorf("ekstraksi vision halaman %d-%d gagal: %w", batch[0].PageNumber, batch[len(batch)-1].PageNumber, err)
			}
			for _, rp := range resPages {
				if rp.PageNumber > 0 && strings.TrimSpace(rp.Markdown) != "" {
					pageMap[rp.PageNumber] = strings.TrimSpace(rp.Markdown)
				}
			}
			// Fallback if model missed one page index or shifted order
			if len(resPages) == len(batch) {
				for idx, bp := range batch {
					if strings.TrimSpace(pageMap[bp.PageNumber]) == "" {
						pageMap[bp.PageNumber] = strings.TrimSpace(resPages[idx].Markdown)
					}
				}
			}
		}
	}

	pageNums := make([]int, 0, len(pageMap))
	for pn := range pageMap {
		pageNums = append(pageNums, pn)
	}
	sort.Ints(pageNums)

	orderedPages := make([]PageMarkdown, 0, len(pageNums))
	var fullMD strings.Builder
	for _, pn := range pageNums {
		md := strings.TrimSpace(pageMap[pn])
		if md == "" {
			continue
		}
		orderedPages = append(orderedPages, PageMarkdown{
			PageNumber: pn,
			Markdown:   md,
		})
		fmt.Fprintf(&fullMD, "<!-- PAGE %d -->\n%s\n\n", pn, md)
	}

	chunks := ChunkPages(orderedPages, 350)
	if len(chunks) == 0 {
		return nil, fmt.Errorf("hasil konversi dokumen kosong")
	}

	embeddedCount := 0
	if p.embedder != nil && p.store.HasVector() {
		texts := make([]string, len(chunks))
		for i, ch := range chunks {
			if ch.Heading != "" {
				texts[i] = ch.Heading + "\n" + ch.Content
			} else {
				texts[i] = ch.Content
			}
		}
		vecs, err := p.embedder.EmbedDocuments(ctx, texts)
		if err != nil {
			log.Printf("[DocBotIngest] Peringatan embed dokumen gagal (lanjut simpan tsvector saja): %v", err)
		} else if len(vecs) == len(chunks) {
			for i := range chunks {
				chunks[i].Embedding = vecs[i]
				if len(vecs[i]) > 0 {
					embeddedCount++
				}
			}
		}
	}

	routeSummary := fmt.Sprintf("FastText=%d hal, Vision=%d hal", fastPages, visionPages)
	if embeddedCount > 0 {
		routeSummary += fmt.Sprintf(", Vec=%d", embeddedCount)
	}
	if err := p.store.SaveReady(ctx, docID, len(triaged), routeSummary, strings.TrimSpace(fullMD.String()), chunks); err != nil {
		return nil, err
	}

	return &ProcessResult{
		DocumentID:   docID,
		Title:        title,
		TotalPages:   len(triaged),
		ChunkCount:   len(chunks),
		RouteSummary: routeSummary,
		CacheHit:     false,
	}, nil
}

func batchFastTextPages(pages []TriagedPage, maxWords int) [][]TriagedPage {
	var batches [][]TriagedPage
	var cur []TriagedPage
	curWords := 0

	for _, p := range pages {
		w := len(strings.Fields(p.RawText))
		if len(cur) > 0 && curWords+w > maxWords {
			batches = append(batches, cur)
			cur = nil
			curWords = 0
		}
		cur = append(cur, p)
		curWords += w
	}
	if len(cur) > 0 {
		batches = append(batches, cur)
	}
	return batches
}

func detectSupportedMIME(filename string, data []byte) (string, error) {
	if len(data) >= 5 && string(data[:5]) == "%PDF-" {
		return "application/pdf", nil
	}
	detected := http.DetectContentType(data)
	switch detected {
	case "image/jpeg", "image/png", "image/webp":
		return detected, nil
	}
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".pdf":
		if bytes.Contains(data[:minInt(len(data), 1024)], []byte("%PDF-")) {
			return "application/pdf", nil
		}
	case ".jpg", ".jpeg":
		return "image/jpeg", nil
	case ".png":
		return "image/png", nil
	case ".webp":
		return "image/webp", nil
	}
	return "", fmt.Errorf("format file tidak didukung (%s). Gunakan PDF, JPG, PNG, atau WEBP", detected)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
