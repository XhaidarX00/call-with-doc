package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	embeddingModel      = "models/gemini-embedding-001"
	embeddingDimensions = 768
	embedOneEndpoint    = "https://generativelanguage.googleapis.com/v1beta/models/gemini-embedding-001:embedContent"
	embedBatchEndpoint  = "https://generativelanguage.googleapis.com/v1beta/models/gemini-embedding-001:batchEmbedContents"
)

// Embedder generates 768-dimensional MRL vectors using gemini-embedding-001.
type Embedder struct {
	apiKey     string
	httpClient *http.Client
}

// NewEmbedder creates a Gemini embedding client.
func NewEmbedder(apiKey string) *Embedder {
	return &Embedder{
		apiKey:     strings.TrimSpace(apiKey),
		httpClient: &http.Client{Timeout: 30 * time.Second},
	}
}

// EmbedQuery embeds a single search query with RETRIEVAL_QUERY taskType.
func (e *Embedder) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, fmt.Errorf("query embedding kosong")
	}

	payload := map[string]any{
		"model": embeddingModel,
		"content": map[string]any{
			"parts": []map[string]string{{"text": q}},
		},
		"taskType":             "RETRIEVAL_QUERY",
		"outputDimensionality": embeddingDimensions,
	}

	body, err := e.postJSON(ctx, embedOneEndpoint, payload)
	if err != nil {
		return nil, err
	}

	var resp struct {
		Embedding struct {
			Values []float32 `json:"values"`
		} `json:"embedding"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("decode embedContent gagal: %w", err)
	}
	if len(resp.Embedding.Values) == 0 {
		return nil, fmt.Errorf("embedding query kosong")
	}
	return resp.Embedding.Values, nil
}

// EmbedDocuments embeds document chunks in batches of up to 100 using RETRIEVAL_DOCUMENT.
func (e *Embedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}

	out := make([][]float32, len(texts))
	const maxBatch = 100

	for start := 0; start < len(texts); start += maxBatch {
		end := start + maxBatch
		if end > len(texts) {
			end = len(texts)
		}

		reqs := make([]map[string]any, 0, end-start)
		for _, txt := range texts[start:end] {
			clean := strings.TrimSpace(txt)
			if clean == "" {
				clean = "-"
			}
			reqs = append(reqs, map[string]any{
				"model": embeddingModel,
				"content": map[string]any{
					"parts": []map[string]string{{"text": clean}},
				},
				"taskType":             "RETRIEVAL_DOCUMENT",
				"outputDimensionality": embeddingDimensions,
			})
		}

		body, err := e.postJSON(ctx, embedBatchEndpoint, map[string]any{"requests": reqs})
		if err != nil {
			return nil, err
		}

		var resp struct {
			Embeddings []struct {
				Values []float32 `json:"values"`
			} `json:"embeddings"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, fmt.Errorf("decode batchEmbedContents gagal: %w", err)
		}
		if len(resp.Embeddings) != (end - start) {
			return nil, fmt.Errorf("jumlah embedding (%d) != jumlah chunk (%d)", len(resp.Embeddings), end-start)
		}
		for i, emb := range resp.Embeddings {
			out[start+i] = emb.Values
		}
	}
	return out, nil
}

func (e *Embedder) postJSON(ctx context.Context, endpoint string, payload any) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", e.apiKey)

	resp, err := e.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embedding HTTP %d: %s", resp.StatusCode, string(body))
	}
	return body, nil
}
