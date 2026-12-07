package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"doc-bot-web/internal/docbot/store"
)

const chatEndpointFmt = "https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent?key=%s"

// ErrUpstreamBusy indicates all models in the fallback chain failed due to temporary 503/429 overload.
var ErrUpstreamBusy = errors.New("server AI sedang mengalami lonjakan trafik sementara (503/429)")

// ChatClient provides multi-turn text Q&A in Telegram DM backed by PostgreSQL tsvector tools.
type ChatClient struct {
	apiKey      string
	modelChain  []string
	endpointFmt string
	store       *store.Store
	embedder    *Embedder
	httpClient  *http.Client

	mu        sync.Mutex
	histories map[int64][]map[string]any
}

// SetEmbedder attaches an optional Gemini embedder for pgvector Hybrid RRF search.
func (c *ChatClient) SetEmbedder(emb *Embedder) {
	c.embedder = emb
}

// NewChatClient creates a DM text-chat assistant with PostgreSQL document search tools
// and an ordered multi-model fallback chain.
func NewChatClient(apiKey string, modelChain []string, st *store.Store) *ChatClient {
	if len(modelChain) == 0 {
		modelChain = []string{"gemini-2.5-flash-lite", "gemini-3.1-flash-lite", "gemma-4-26b-a4b-it", "gemma-4-31b-it"}
	}
	return &ChatClient{
		apiKey:      apiKey,
		modelChain:  modelChain,
		endpointFmt: chatEndpointFmt,
		store:       st,
		httpClient:  &http.Client{Timeout: 60 * time.Second},
		histories:   make(map[int64][]map[string]any),
	}
}

// ResetHistory clears global (ownerUserID=0) conversation turns.
func (c *ChatClient) ResetHistory() {
	c.ResetHistoryForUser(0)
}

// ResetHistoryForUser clears conversation turns for a specific Telegram user.
func (c *ChatClient) ResetHistoryForUser(ownerUserID int64) {
	c.mu.Lock()
	delete(c.histories, ownerUserID)
	c.mu.Unlock()
}

// Ask handles one DM text prompt globally (ownerUserID=0).
func (c *ChatClient) Ask(ctx context.Context, userText string) (string, error) {
	return c.AskForUser(ctx, 0, userText)
}

// AskForUser handles one DM text prompt scoped to ownerUserID's documents and conversation history.
func (c *ChatClient) AskForUser(ctx context.Context, ownerUserID int64, userText string) (string, error) {
	c.mu.Lock()
	orig := c.histories[ownerUserID]
	historySnapshot := make([]map[string]any, len(orig))
	copy(historySnapshot, orig)
	c.mu.Unlock()

	userTurn := map[string]any{
		"role":  "user",
		"parts": []map[string]any{{"text": userText}},
	}
	contents := append(historySnapshot, userTurn)

	const sysPrompt = `Kamu adalah asisten belajar dan dokumen di Telegram DM berbahasa Indonesia.
Kamu terhubung dengan database dokumen milik user.

ATURAN:
1. Jika user menanyakan materi pelajaran, definisi, soal, rumus, atau isi dokumen apa pun, WAJIB panggil tool search_document terlebih dahulu (atau list_documents jika user menanyakan daftar dokumen yang tersimpan).
2. Jawablah secara jelas, terstruktur, dan akurat berdasarkan hasil tool. Cantumkan nama dokumen dan nomor halaman sumbernya bila tersedia.
3. Jika hasil pencarian tidak memuat informasi yang ditanyakan, katakan jujur bahwa informasi tersebut belum ditemukan di dokumen yang tersimpan. Jangan mengarang isi dokumen.
4. Untuk sapaan atau obrolan umum yang tidak menyangkut dokumen, jawab ramah dan singkat.
5. Gunakan format yang mendukung Telegram secara rapi: pakai **bold** (atau <b>...</b>) untuk penekanan/judul bagian, *italic* (atau <i>...</i>) untuk istilah, ` + "`kode`" + ` untuk simbol/ekspresi singkat, blok ` + "```...```" + ` untuk hitungan bersusun/langkah perhitungan/kode, dan > kutipan untuk catatan penting. DILARANG memakai sintaks LaTeX ($$...$$, $...$, \begin{array}, \begin{matrix}, \frac, \hline, \\) karena Telegram tidak merender LaTeX; untuk penjumlahan/perkalian bersusun gunakan blok ` + "```...```" + ` dengan spasi rata kanan dan garis -------, dan untuk simbol matematika inline gunakan Unicode (×, ÷, ², √, ≤, ≥, ≠, a/b). Hindari tabel Markdown lebar agar rapi di layar HP.`

	tools := []map[string]any{
		{
			"functionDeclarations": []map[string]any{
				{
					"name":        "search_document",
					"description": "Mencari potongan materi yang relevan di database dokumen PostgreSQL berdasarkan kata kunci topik, bab, rumus, atau istilah.",
					"parameters": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"query": map[string]any{
								"type":        "string",
								"description": "Kata kunci atau frasa pencarian dokumen (misal: 'pecahan senilai', 'keliling persegi', 'bab 2').",
							},
						},
						"required": []string{"query"},
					},
				},
				{
					"name":        "list_documents",
					"description": "Melihat daftar seluruh dokumen yang sudah tersimpan dan siap digunakan di database.",
					"parameters": map[string]any{
						"type":       "object",
						"properties": map[string]any{},
					},
				},
			},
		},
	}

	var finalText string
	for round := 0; round < 5; round++ {
		resp, err := c.callModelWithFallback(ctx, sysPrompt, contents, tools)
		if err != nil {
			return "", err
		}
		if len(resp.Candidates) == 0 {
			return "", fmt.Errorf("respons Gemini kosong")
		}

		parts := resp.Candidates[0].Content.Parts
		contents = append(contents, map[string]any{
			"role":  "model",
			"parts": parts,
		})

		var fnCalls []struct {
			Name string         `json:"name"`
			Args map[string]any `json:"args"`
		}
		var textBuf strings.Builder
		for _, p := range parts {
			if p.FunctionCall != nil {
				fnCalls = append(fnCalls, *p.FunctionCall)
			}
			if !p.Thought && p.Text != "" {
				textBuf.WriteString(p.Text)
			}
		}

		if len(fnCalls) == 0 {
			finalText = strings.TrimSpace(textBuf.String())
			break
		}

		toolRespParts := make([]map[string]any, 0, len(fnCalls))
		for _, fc := range fnCalls {
			out := c.executeTool(ctx, ownerUserID, fc.Name, fc.Args)
			toolRespParts = append(toolRespParts, map[string]any{
				"functionResponse": map[string]any{
					"name":     fc.Name,
					"response": out,
				},
			})
		}
		contents = append(contents, map[string]any{
			"role":  "user",
			"parts": toolRespParts,
		})
	}

	if finalText == "" {
		finalText = "Maaf, saya belum berhasil menyusun jawaban dari dokumen tersebut."
	}

	// Store compact user/model text turn in per-user rolling history (max 16 messages = 8 exchanges)
	c.mu.Lock()
	hist := append(c.histories[ownerUserID], userTurn, map[string]any{
		"role":  "model",
		"parts": []map[string]any{{"text": finalText}},
	})
	if len(hist) > 16 {
		hist = hist[len(hist)-16:]
	}
	c.histories[ownerUserID] = hist
	c.mu.Unlock()

	return finalText, nil
}

func (c *ChatClient) executeTool(ctx context.Context, ownerUserID int64, name string, args map[string]any) map[string]any {
	switch name {
	case "list_documents":
		docs, err := c.store.ListDocumentsForOwner(ctx, ownerUserID)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		items := make([]map[string]any, 0, len(docs))
		for _, d := range docs {
			if d.Status != store.StatusReady {
				continue
			}
			items = append(items, map[string]any{
				"id":          d.ID,
				"title":       d.Title,
				"filename":    d.Filename,
				"total_pages": d.TotalPages,
				"chunks":      d.ChunkCount,
			})
		}
		return map[string]any{"ok": true, "documents": items}

	case "search_document":
		q, _ := args["query"].(string)
		var hits []store.ChunkHit
		var err error
		if c.embedder != nil && c.store.HasVector() {
			eCtx, eCancel := context.WithTimeout(ctx, 4*time.Second)
			vec, embErr := c.embedder.EmbedQuery(eCtx, q)
			eCancel()
			if embErr != nil {
				log.Printf("[DocBotChat] EmbedQuery gagal (fallback FTS): %v", embErr)
			}
			hits, err = c.store.SearchHybridForOwner(ctx, ownerUserID, q, vec, 5)
		} else {
			hits, err = c.store.SearchChunksForOwner(ctx, ownerUserID, q, 5)
		}
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		if len(hits) == 0 {
			hits, _ = c.store.GetDocumentSampleForOwner(ctx, ownerUserID, 0, 3)
			return map[string]any{
				"ok":               true,
				"exact_match":      false,
				"fallback_samples": hits,
			}
		}
		return map[string]any{
			"ok":          true,
			"exact_match": true,
			"hits":        hits,
		}

	default:
		return map[string]any{"ok": false, "error": "tool tidak dikenal"}
	}
}

type chatAPIResponse struct {
	Candidates []struct {
		Content struct {
			Parts []chatPart `json:"parts"`
		} `json:"content"`
	} `json:"candidates"`
}

type chatPart struct {
	Text         string `json:"text,omitempty"`
	Thought      bool   `json:"thought,omitempty"`
	FunctionCall *struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"functionCall,omitempty"`
}

func (c *ChatClient) callModelWithFallback(
	ctx context.Context,
	sysPrompt string,
	contents []map[string]any,
	tools []map[string]any,
) (*chatAPIResponse, error) {
	var lastErr error
	allBusy := true

	for _, m := range c.modelChain {
		for attempt := 0; attempt < 2; attempt++ {
			resp, status, err := c.doCall(ctx, m, sysPrompt, contents, tools)
			if err == nil {
				return resp, nil
			}
			lastErr = err
			log.Printf("[DocBotChat] Model %s (attempt %d) gagal HTTP %d: %v", m, attempt+1, status, err)

			if isTransientHTTP(status, err) {
				if attempt == 0 {
					backoff := time.Duration(1500*(attempt+1)) * time.Millisecond
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(backoff):
					}
					continue
				}
				break // move to next model in fallback chain
			}

			allBusy = false
			if status == http.StatusNotFound || status == http.StatusBadRequest {
				break // try next model in chain
			}
			return nil, err
		}
	}

	if allBusy && lastErr != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstreamBusy, lastErr)
	}
	return nil, lastErr
}

func isTransientHTTP(status int, err error) bool {
	if status == http.StatusTooManyRequests ||
		status == http.StatusServiceUnavailable ||
		status == http.StatusBadGateway ||
		status == http.StatusGatewayTimeout ||
		status == http.StatusInternalServerError {
		return true
	}
	return status == 0 && err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

func (c *ChatClient) doCall(
	ctx context.Context,
	model string,
	sysPrompt string,
	contents []map[string]any,
	tools []map[string]any,
) (*chatAPIResponse, int, error) {
	modelName := strings.TrimPrefix(model, "models/")
	epFmt := c.endpointFmt
	if epFmt == "" {
		epFmt = chatEndpointFmt
	}
	endpoint := fmt.Sprintf(epFmt, modelName, c.apiKey)

	payload := map[string]any{
		"systemInstruction": map[string]any{
			"parts": []map[string]any{{"text": sysPrompt}},
		},
		"contents": contents,
		"tools":    tools,
		"generationConfig": map[string]any{
			"temperature":     0.3,
			"maxOutputTokens": 2048,
		},
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("gemini chat %s HTTP %d: %s", modelName, resp.StatusCode, string(body))
	}

	var out chatAPIResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, resp.StatusCode, err
	}
	return &out, resp.StatusCode, nil
}
