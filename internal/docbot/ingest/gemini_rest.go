package ingest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"golang.org/x/time/rate"
)

const geminiRestEndpoint = "https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent?key=%s"

// GeminiExtractor calls Gemini REST API with RPM rate limiting and multi-model fallback chain.
type GeminiExtractor struct {
	apiKey      string
	textChain   []string
	visionChain []string
	httpClient  *http.Client
	limiter     *rate.Limiter
}

// VisionPageResult represents one extracted page from a multi-image Vision batch.
type VisionPageResult struct {
	PageNumber   int    `json:"page_number"`
	DetectedType string `json:"detected_type"`
	Markdown     string `json:"markdown"`
}

type visionBatchResponse struct {
	Pages []VisionPageResult `json:"pages"`
}

// NewGeminiExtractor creates a rate-limited extractor (8 RPM, burst=1) with ordered model chains.
func NewGeminiExtractor(apiKey string, textChain, visionChain []string) *GeminiExtractor {
	if len(textChain) == 0 {
		textChain = []string{"gemini-2.5-flash-lite", "gemini-3.1-flash-lite", "gemma-4-26b-a4b-it", "gemma-4-31b-it"}
	}
	if len(visionChain) == 0 {
		visionChain = textChain
	}
	return &GeminiExtractor{
		apiKey:      apiKey,
		textChain:   textChain,
		visionChain: visionChain,
		httpClient:  &http.Client{Timeout: 120 * time.Second},
		limiter:     rate.NewLimiter(rate.Every(7500*time.Millisecond), 1), // 8 RPM max, no burst spike
	}
}

// CleanTextSegment cleans raw PDF-extracted text into structured Markdown without JSON wrapping.
func (g *GeminiExtractor) CleanTextSegment(ctx context.Context, pages []TriagedPage) (string, error) {
	var rawBuilder strings.Builder
	for _, p := range pages {
		fmt.Fprintf(&rawBuilder, "\n<!-- PAGE %d -->\n%s\n", p.PageNumber, p.RawText)
	}

	const sysPrompt = `Anda adalah parser struktur dokumen akademik. Anda menerima teks mentah hasil ekstraksi PDF yang dipisahkan penanda <!-- PAGE N -->.

ATURAN PEMROSESAN:
1. PERTAHANKAN seluruh penanda <!-- PAGE N --> persis di awal bagian setiap halaman agar nomor halaman tetap terlacak.
2. Gabungkan kembali kalimat yang terpotong karena pergantian baris di tengah paragraf.
3. Hapus nomor halaman berulang, watermark, dan header/footer yang memutus alur baca.
4. Susun judul bab, sub-bab, daftar bernomor, dan poin menggunakan sintaks Markdown (#, ##, ###).
5. Format rumus matematika dalam sintaks LaTeX inline ($...$) atau blok ($$...$$), dan tabel ke format tabel Markdown valid.
6. DILARANG meringkas, menghapus isi materi, atau mengubah makna penulis.
7. Kembalikan LANGSUNG hasil Markdown tanpa pembungkus kode json/markdown di bagian paling luar dan tanpa basa-basi pembuka/penutup.`

	parts := []map[string]any{
		{"text": "Rapikan teks dokumen berikut menjadi Markdown terstruktur:\n" + rawBuilder.String()},
	}

	genCfg := map[string]any{
		"temperature":     0.1,
		"maxOutputTokens": 8192,
	}

	out, err := g.callWithFallback(ctx, g.textChain, sysPrompt, parts, genCfg)
	if err != nil {
		return "", err
	}
	return stripOuterMarkdownFence(out), nil
}

// ExtractVisionBatch sends up to 2-4 pages as separate multi-image parts in 1 API call.
func (g *GeminiExtractor) ExtractVisionBatch(ctx context.Context, pages []TriagedPage) ([]VisionPageResult, error) {
	const sysPrompt = `Anda adalah mesin ekstraksi dokumen akademik presisi tinggi. Anda menerima satu atau beberapa gambar halaman dokumen yang masing-masing diawali label [HALAMAN N].

ATURAN PEMROSESAN:
1. Proses setiap gambar sesuai nomor [HALAMAN N] dan isi "page_number" dengan angka N tersebut.
2. Pertahankan hierarki judul (#, ##, ###) dan daftar poin secara akurat.
3. Rumus matematika, fisika, atau notasi bilangan/pecahan WAJIB ditulis dalam LaTeX ($...$ atau $$...$$). Di dalam JSON string, pastikan setiap backslash LaTeX di-escape ganda (contoh: "\\frac{1}{2}", "\\times").
4. Konversi seluruh tabel menjadi tabel Markdown valid.
5. Jika terdapat gambar bangun datar, garis bilangan, grafik, atau ilustrasi soal, ringkas isi visualnya di dalam kutipan: > [Visual: deskripsi singkat isi gambar/diagram].
6. Jangan menambahkan komentar di luar skema JSON.`

	parts := make([]map[string]any, 0, len(pages)*2+1)
	pageNums := make([]string, 0, len(pages))
	for _, p := range pages {
		pageNums = append(pageNums, fmt.Sprintf("%d", p.PageNumber))
		hint := ""
		if strings.TrimSpace(p.RawText) != "" {
			hint = "\nPetunjuk teks mentah halaman ini (verifikasi terhadap gambar):\n" + truncateStr(p.RawText, 1200)
		}
		parts = append(parts, map[string]any{
			"text": fmt.Sprintf("[HALAMAN %d]%s", p.PageNumber, hint),
		})
		parts = append(parts, map[string]any{
			"inline_data": map[string]any{
				"mime_type": p.ImageMIME,
				"data":      base64.StdEncoding.EncodeToString(p.ImageBytes),
			},
		})
	}
	parts = append(parts, map[string]any{
		"text": fmt.Sprintf("Ekstrak semua halaman (%s) ke dalam JSON sesuai skema.", strings.Join(pageNums, ", ")),
	})

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pages": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"page_number":   map[string]any{"type": "integer"},
						"detected_type": map[string]any{"type": "string", "enum": []string{"slide", "notes", "textbook", "table", "diagram"}},
						"markdown":      map[string]any{"type": "string"},
					},
					"required": []string{"page_number", "detected_type", "markdown"},
				},
			},
		},
		"required": []string{"pages"},
	}

	genCfg := map[string]any{
		"temperature":        0.1,
		"maxOutputTokens":    8192,
		"responseMimeType":   "application/json",
		"responseJsonSchema": schema,
	}

	raw, err := g.callWithFallback(ctx, g.visionChain, sysPrompt, parts, genCfg)
	if err != nil {
		return nil, err
	}

	parsed, err := parseVisionJSON(raw)
	if err != nil {
		return nil, err
	}

	// Sanitize any control characters caused by unescaped LaTeX backslashes (\frac -> \f, \theta -> \t, etc.)
	for i := range parsed.Pages {
		parsed.Pages[i].Markdown = repairLatexControlChars(parsed.Pages[i].Markdown)
	}
	return parsed.Pages, nil
}

func (g *GeminiExtractor) callWithFallback(
	ctx context.Context,
	models []string,
	sysPrompt string,
	parts []map[string]any,
	genCfg map[string]any,
) (string, error) {
	var lastErr error
	for _, model := range models {
		for attempt := 0; attempt < 2; attempt++ {
			if err := g.limiter.Wait(ctx); err != nil {
				return "", err
			}
			txt, status, err := g.doGenerateContent(ctx, model, sysPrompt, parts, genCfg)
			if err == nil {
				return txt, nil
			}
			lastErr = err
			log.Printf("[DocBotIngest] Model %s (attempt %d) gagal HTTP %d: %v", model, attempt+1, status, err)

			transient := status == http.StatusTooManyRequests ||
				status == http.StatusServiceUnavailable ||
				status == http.StatusBadGateway ||
				status == http.StatusGatewayTimeout ||
				status == http.StatusInternalServerError ||
				(status == 0 && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded))

			if transient {
				if attempt == 0 {
					select {
					case <-ctx.Done():
						return "", ctx.Err()
					case <-time.After(2 * time.Second):
						continue
					}
				}
				break // try next model in fallback chain
			}
			if status == http.StatusNotFound || status == http.StatusBadRequest {
				break // try next model in chain
			}
			return "", err
		}
	}
	return "", lastErr
}

func (g *GeminiExtractor) doGenerateContent(
	ctx context.Context,
	model string,
	sysPrompt string,
	parts []map[string]any,
	genCfg map[string]any,
) (string, int, error) {
	modelName := strings.TrimPrefix(model, "models/")
	endpoint := fmt.Sprintf(geminiRestEndpoint, modelName, g.apiKey)

	reqBody := map[string]any{
		"systemInstruction": map[string]any{
			"parts": []map[string]any{{"text": sysPrompt}},
		},
		"contents": []map[string]any{
			{"role": "user", "parts": parts},
		},
		"generationConfig": genCfg,
	}

	data, err := json.Marshal(reqBody)
	if err != nil {
		return "", 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return "", resp.StatusCode, err
	}

	if resp.StatusCode != http.StatusOK {
		return "", resp.StatusCode, fmt.Errorf("gemini %s HTTP %d: %s", modelName, resp.StatusCode, truncateStr(string(body), 300))
	}

	var apiResp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return "", resp.StatusCode, fmt.Errorf("decode respons gemini gagal: %w", err)
	}
	if len(apiResp.Candidates) == 0 {
		return "", resp.StatusCode, fmt.Errorf("respons gemini kosong (tidak ada candidate)")
	}

	var out strings.Builder
	for _, p := range apiResp.Candidates[0].Content.Parts {
		if p.Thought {
			continue
		}
		out.WriteString(p.Text)
	}
	res := strings.TrimSpace(out.String())
	if res == "" {
		return "", resp.StatusCode, fmt.Errorf("teks output gemini kosong")
	}
	return res, resp.StatusCode, nil
}

func parseVisionJSON(raw string) (*visionBatchResponse, error) {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.TrimPrefix(cleaned, "```json")
	cleaned = strings.TrimPrefix(cleaned, "```JSON")
	cleaned = strings.TrimPrefix(cleaned, "```")
	cleaned = strings.TrimSuffix(cleaned, "```")
	cleaned = strings.TrimSpace(cleaned)

	var resp visionBatchResponse
	if err := json.Unmarshal([]byte(cleaned), &resp); err == nil {
		return &resp, nil
	}

	// Repair unescaped LaTeX backslashes (e.g. \alpha, \sqrt) that make JSON invalid
	repaired := escapeInvalidJSONBackslashes(cleaned)
	if err := json.Unmarshal([]byte(repaired), &resp); err != nil {
		return nil, fmt.Errorf("parse JSON vision gagal: %w", err)
	}
	return &resp, nil
}

func escapeInvalidJSONBackslashes(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 32)
	inString := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '"' {
			// Count preceding consecutive backslashes
			bs := 0
			for j := i - 1; j >= 0 && s[j] == '\\'; j-- {
				bs++
			}
			if bs%2 == 0 {
				inString = !inString
			}
			b.WriteByte(ch)
			continue
		}
		if inString && ch == '\\' && i+1 < len(s) {
			next := s[i+1]
			switch next {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't', 'u':
				b.WriteByte(ch)
			default:
				b.WriteString(`\\`)
			}
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func repairLatexControlChars(s string) string {
	replacements := []struct {
		ctrl string
		fix  string
	}{
		{"\frac", `\frac`}, // \x0c + "rac"
		{"\x0crac", `\frac`},
		{"\x08eta", `\beta`},
		{"\x08ar", `\bar`},
		{"\x08egin", `\begin`},
		{"\theta", `\theta`}, // \t + "heta"
		{"\times", `\times`},
		{"\text", `\text`},
		{"\triangle", `\triangle`},
		{"\rightarrow", `\rightarrow`},
		{"\rho", `\rho`},
	}
	out := s
	for _, r := range replacements {
		if r.ctrl != r.fix {
			out = strings.ReplaceAll(out, r.ctrl, r.fix)
		}
	}
	return out
}

func stripOuterMarkdownFence(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```markdown") {
		s = strings.TrimPrefix(s, "```markdown")
		s = strings.TrimSuffix(s, "```")
	} else if strings.HasPrefix(s, "```md") {
		s = strings.TrimPrefix(s, "```md")
		s = strings.TrimSuffix(s, "```")
	}
	return strings.TrimSpace(s)
}

func truncateStr(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
