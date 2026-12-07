package gemini

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"doc-bot-web/internal/docbot/store"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const geminiLiveWSURL = "wss://generativelanguage.googleapis.com/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"

// LiveCallbacks receives audio chunks, interruption signals, and explicit formatted messages from a Live session.
type LiveCallbacks struct {
	OnAudioChunk  func(pcm24k []byte)
	OnInterrupted func()
	OnHybridText  func(formattedText string)
}

// LiveSession manages one Gemini Live WebSocket session bound to an active call.
type LiveSession struct {
	apiKey      string
	model       string
	voice       string
	ownerUserID int64
	store       *store.Store
	embedder    *Embedder
	cb          LiveCallbacks

	mu         sync.Mutex
	writeMu    sync.Mutex
	conn       *websocket.Conn
	setupReady chan struct{}

	rxAudioChunks atomic.Int64
}

// NewLiveSession constructs a Gemini Live session for real-time voice + document tools.
func NewLiveSession(apiKey, model, voice string, st *store.Store, cb LiveCallbacks) *LiveSession {
	return &LiveSession{
		apiKey: apiKey,
		model:  model,
		voice:  voice,
		store:  st,
		cb:     cb,
	}
}

// SetOwnerUserID scopes search_document and list_documents to a specific Telegram user ID.
func (l *LiveSession) SetOwnerUserID(userID int64) {
	l.ownerUserID = userID
}

// SetEmbedder attaches an optional Gemini embedder for pgvector Hybrid RRF search.
func (l *LiveSession) SetEmbedder(emb *Embedder) {
	l.embedder = emb
}

// Run maintains the Live WebSocket session until ctx is cancelled (with auto-reconnect).
func (l *LiveSession) Run(ctx context.Context) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := l.connectAndServe(ctx)
		if ctx.Err() != nil {
			return
		}
		log.Printf("[DocBotLive] Koneksi Gemini Live terputus (%v). Reconnect dalam %v...", err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 10*time.Second {
			backoff *= 2
		}
	}
}

func (l *LiveSession) connectAndServe(ctx context.Context) error {
	u, err := url.Parse(geminiLiveWSURL)
	if err != nil {
		return err
	}
	q := u.Query()
	q.Set("key", l.apiKey)
	u.RawQuery = q.Encode()

	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(dialCtx, u.String(), nil)
	if err != nil {
		return fmt.Errorf("dial Gemini Live gagal: %w", err)
	}
	conn.SetReadLimit(4 * 1024 * 1024)

	setupReady := make(chan struct{})
	l.mu.Lock()
	l.conn = conn
	l.setupReady = setupReady
	l.mu.Unlock()

	defer func() {
		l.mu.Lock()
		if l.conn == conn {
			l.conn = nil
		}
		l.mu.Unlock()
		_ = conn.Close(websocket.StatusNormalClosure, "closing")
	}()

	const sysPrompt = `Kamu adalah asisten belajar pribadi di panggilan telepon Telegram berbahasa Indonesia.
Kamu tersambung langsung ke database dokumen milik user.

ATURAN PENTING PANGGILAN SUARA:
1. Kamu berada di panggilan telepon 1-on-1. Dengarkan dan jawab langsung setiap pertanyaan user tanpa menunggu kata panggilan.
2. Setiap kali user bertanya tentang isi materi, soal, rumus, bab, atau dokumen apa pun, WAJIB panggil tool search_document terlebih dahulu (atau list_documents untuk melihat dokumen yang tersedia).
3. Saat berbicara lewat suara:
   - Bacakan rumus atau pecahan matematika dengan bahasa lisan yang natural dan mudah didengar (misal: "dua per tiga", "lima dikali empat", "akar kuadrat dari sembilan"), JANGAN membacakan sintaks LaTeX seperti "backslash frac" atau simbol markdown.
   - Jawab singkat, jelas, dan komunikatif seperti guru/tutor privat di telepon (2-4 kalimat per giliran, kecuali user meminta penjelasan langkah demi langkah).
4. ATURAN PENGIRIMAN PESAN TERFORMAT KE CHAT (send_formatted_message):
   - JANGAN mengirim ringkasan atau transkrip obrolan biasa ke chat.
   - Panggil tool send_formatted_message HANYA ketika kamu ingin mengirimkan CONTOH, LATIHAN SOAL, RUMUS, POTONGAN KODE, atau langkah hitungan tertulis kepada pengguna (atau jika pengguna memintanya langsung).
   - Isi parameter formatted_text WAJIB sudah diformat rapi menggunakan HTML Telegram (<b>tebal</b>, <i>miring</i>, <code>kode/angka</code>, <pre><code>blok kode/langkah</code></pre>, <blockquote>kutipan</blockquote>) atau Markdown (**tebal**, *miring*, ` + "`kode`" + `, ` + "```blok```" + `, > kutipan) agar tampil terstruktur di Telegram.
   - DILARANG memakai sintaks LaTeX ($$...$$, $...$, \begin{array}, \begin{matrix}, \frac, \hline, \\) pada formatted_text karena Telegram tidak merender LaTeX. Untuk hitungan bersusun gunakan blok <pre>...</pre> atau ` + "```...```" + ` dengan spasi rata kanan dan garis -------; untuk simbol matematika inline gunakan Unicode (×, ÷, ², √, ≤, ≥, ≠, a/b).
5. Jika materi tidak ditemukan di dokumen setelah memanggil search_document, katakan jujur bahwa informasi tersebut tidak ada di dokumen tersimpan.`

	tools := []map[string]any{
		{
			"functionDeclarations": []map[string]any{
				{
					"name":        "search_document",
					"description": "Mencari potongan materi di database dokumen PostgreSQL berdasarkan kata kunci topik, rumus, soal, atau bab.",
					"parameters": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"query": map[string]any{
								"type":        "string",
								"description": "Kata kunci pencarian materi (contoh: 'pecahan senilai', 'pembagian', 'bangun datar').",
							},
						},
						"required": []string{"query"},
					},
				},
				{
					"name":        "list_documents",
					"description": "Melihat daftar dokumen yang tersimpan di database.",
					"parameters": map[string]any{
						"type":       "object",
						"properties": map[string]any{},
					},
				},
				{
					"name":        "send_formatted_message",
					"behavior":    "NON_BLOCKING",
					"description": "Mengirim pesan terformat ke chat Telegram DM HANYA ketika ingin memberikan contoh, soal, rumus, kode, atau catatan terstruktur kepada pengguna.",
					"parameters": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"title": map[string]any{
								"type":        "string",
								"description": "Judul singkat pesan (opsional), misalnya 'Contoh Soal Pecahan'.",
							},
							"formatted_text": map[string]any{
								"type":        "string",
								"description": "Isi pesan yang WAJIB sudah diformat memakai HTML Telegram (<b>, <i>, <code>, <pre>, <blockquote>) atau Markdown (**bold**, *italic*, `code`, ```block```).",
							},
						},
						"required": []string{"formatted_text"},
					},
				},
			},
		},
	}

	setupMsg := map[string]any{
		"setup": map[string]any{
			"model": l.model,
			"generationConfig": map[string]any{
				"responseModalities": []string{"AUDIO"},
				"speechConfig": map[string]any{
					"languageCode": "id-ID",
					"voiceConfig": map[string]any{
						"prebuiltVoiceConfig": map[string]any{
							"voiceName": l.voice,
						},
					},
				},
			},
			"inputAudioTranscription":  map[string]any{},
			"outputAudioTranscription": map[string]any{},
			"tools":                    tools,
			"systemInstruction": map[string]any{
				"parts": []map[string]string{
					{"text": sysPrompt},
				},
			},
		},
	}

	wCtx, wCancel := context.WithTimeout(ctx, 10*time.Second)
	err = wsjson.Write(wCtx, conn, setupMsg)
	wCancel()
	if err != nil {
		return fmt.Errorf("kirim setup Gemini Live gagal: %w", err)
	}

	pingCtx, pingCancel := context.WithCancel(ctx)
	defer pingCancel()
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-pingCtx.Done():
				return
			case <-ticker.C:
				pCtx, pCancel := context.WithTimeout(pingCtx, 5*time.Second)
				err := conn.Ping(pCtx)
				pCancel()
				if err != nil {
					_ = conn.Close(websocket.StatusGoingAway, "ping timeout")
					return
				}
			}
		}
	}()

	var setupOnce sync.Once
	var turnTranscript strings.Builder

	for {
		var raw json.RawMessage
		if err := wsjson.Read(ctx, conn, &raw); err != nil {
			return err
		}

		var msg liveMsg
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}

		if msg.SetupComplete != nil {
			setupOnce.Do(func() {
				close(setupReady)
				log.Println("[DocBotLive] Sesi Gemini Live + Tools siap!")
			})
		}

		if msg.ToolCall != nil && len(msg.ToolCall.FunctionCalls) > 0 {
			go l.handleToolCalls(ctx, conn, msg.ToolCall.FunctionCalls)
		}

		if msg.ServerContent != nil {
			if msg.ServerContent.Interrupted {
				log.Println("[DocBotLive] Respon diinterupsi oleh suara pengguna (barge-in).")
				turnTranscript.Reset()
				if l.cb.OnInterrupted != nil {
					l.cb.OnInterrupted()
				}
			}

			// Log only locally for console debugging; never auto-send transcript to Telegram DM!
			if msg.ServerContent.OutputTranscription != nil && msg.ServerContent.OutputTranscription.Text != "" {
				turnTranscript.WriteString(msg.ServerContent.OutputTranscription.Text)
			}

			if msg.ServerContent.ModelTurn != nil {
				for _, part := range msg.ServerContent.ModelTurn.Parts {
					if part.InlineData != nil && part.InlineData.Data != "" {
						pcm, err := base64.StdEncoding.DecodeString(part.InlineData.Data)
						if err != nil {
							log.Printf("[DocBotLive] Gagal decode audio base64: %v", err)
							continue
						}
						if len(pcm) > 0 {
							n := l.rxAudioChunks.Add(1)
							if n == 1 || n%100 == 0 {
								log.Printf("[DocBotLive] Audio PCM 24kHz diterima dari Gemini (chunk #%d, %d bytes)", n, len(pcm))
							}
							if l.cb.OnAudioChunk != nil {
								l.cb.OnAudioChunk(pcm)
							}
						}
					}
				}
			}

			if msg.ServerContent.TurnComplete {
				if txt := strings.TrimSpace(turnTranscript.String()); txt != "" {
					log.Printf("[DocBotLive][VoiceLog] %s", txt)
				}
				turnTranscript.Reset()
			}
		}
	}
}

func (l *LiveSession) handleToolCalls(ctx context.Context, conn *websocket.Conn, calls []liveFuncCall) {
	responses := make([]map[string]any, 0, len(calls))
	for _, fc := range calls {
		log.Printf("[DocBotLive][Tool] %s(%v)", fc.Name, fc.Args)
		var res map[string]any
		switch fc.Name {
		case "list_documents":
			docs, err := l.store.ListDocumentsForOwner(ctx, l.ownerUserID)
			if err != nil {
				res = map[string]any{"ok": false, "error": err.Error()}
			} else {
				items := make([]map[string]any, 0, len(docs))
				for _, d := range docs {
					if d.Status == store.StatusReady {
						items = append(items, map[string]any{
							"id":          d.ID,
							"title":       d.Title,
							"total_pages": d.TotalPages,
						})
					}
				}
				res = map[string]any{"ok": true, "documents": items}
			}

		case "search_document":
			q, _ := fc.Args["query"].(string)
			var hits []store.ChunkHit
			var err error
			if l.embedder != nil && l.store.HasVector() {
				eCtx, eCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
				vec, embErr := l.embedder.EmbedQuery(eCtx, q)
				eCancel()
				if embErr != nil {
					log.Printf("[DocBotLive] EmbedQuery gagal (fallback FTS): %v", embErr)
				}
				hits, err = l.store.SearchHybridForOwner(ctx, l.ownerUserID, q, vec, 4)
			} else {
				hits, err = l.store.SearchChunksForOwner(ctx, l.ownerUserID, q, 4)
			}
			if err != nil {
				res = map[string]any{"ok": false, "error": err.Error()}
			} else if len(hits) == 0 {
				samples, _ := l.store.GetDocumentSampleForOwner(ctx, l.ownerUserID, 0, 2)
				res = map[string]any{"ok": true, "exact_match": false, "samples": samples}
			} else {
				res = map[string]any{
					"ok":          true,
					"exact_match": true,
					"hits":        hits,
				}
			}

		case "send_formatted_message":
			title, _ := fc.Args["title"].(string)
			body, _ := fc.Args["formatted_text"].(string)
			if strings.TrimSpace(body) == "" {
				// Backward safety if model passes "content"
				body, _ = fc.Args["content"].(string)
			}
			if strings.TrimSpace(body) == "" {
				res = map[string]any{"ok": false, "error": "formatted_text kosong", "scheduling": "SILENT"}
				break
			}
			msg := strings.TrimSpace(body)
			if t := strings.TrimSpace(title); t != "" {
				msg = "<b>" + escapeMinimalHTML(t) + "</b>\n\n" + msg
			}
			if l.cb.OnHybridText != nil {
				go l.cb.OnHybridText(msg)
			}
			res = map[string]any{
				"ok":         true,
				"sent":       true,
				"scheduling": "SILENT",
			}

		default:
			res = map[string]any{"ok": false, "error": "tool tidak dikenal"}
		}

		responses = append(responses, map[string]any{
			"id":       fc.ID,
			"name":     fc.Name,
			"response": res,
		})
	}

	payload := map[string]any{
		"toolResponse": map[string]any{
			"functionResponses": responses,
		},
	}

	wCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	l.writeMu.Lock()
	err := wsjson.Write(wCtx, conn, payload)
	l.writeMu.Unlock()
	if err != nil {
		log.Printf("[DocBotLive] Gagal kirim toolResponse: %v", err)
	}
}

func escapeMinimalHTML(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}

// SendAudioRealtime streams 16 kHz mono PCM16 audio chunks into the active Live session.
func (l *LiveSession) SendAudioRealtime(ctx context.Context, pcm16k []byte) {
	if len(pcm16k) == 0 {
		return
	}
	l.mu.Lock()
	conn := l.conn
	ready := l.setupReady
	l.mu.Unlock()

	if conn == nil || ready == nil {
		return
	}
	select {
	case <-ready:
	default:
		return
	}

	payload := map[string]any{
		"realtimeInput": map[string]any{
			"audio": map[string]any{
				"mimeType": "audio/pcm;rate=16000",
				"data":     base64.StdEncoding.EncodeToString(pcm16k),
			},
		},
	}

	wCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	l.writeMu.Lock()
	_ = wsjson.Write(wCtx, conn, payload)
	l.writeMu.Unlock()
}

// SendGreeting sends an initial text prompt once the call connects so the bot greets the user.
func (l *LiveSession) SendGreeting(ctx context.Context, prompt string) {
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		l.mu.Lock()
		conn, ready := l.conn, l.setupReady
		l.mu.Unlock()
		if conn != nil && ready != nil {
			select {
			case <-ready:
				payload := map[string]any{
					"clientContent": map[string]any{
						"turns": []map[string]any{
							{
								"role":  "user",
								"parts": []map[string]string{{"text": prompt}},
							},
						},
						"turnComplete": true,
					},
				}
				wCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
				l.writeMu.Lock()
				_ = wsjson.Write(wCtx, conn, payload)
				l.writeMu.Unlock()
				cancel()
				return
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

type liveMsg struct {
	SetupComplete *json.RawMessage   `json:"setupComplete"`
	ToolCall      *liveToolCall      `json:"toolCall"`
	ServerContent *liveServerContent `json:"serverContent"`
}

type liveToolCall struct {
	FunctionCalls []liveFuncCall `json:"functionCalls"`
}

type liveFuncCall struct {
	ID   string         `json:"id"`
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

type liveServerContent struct {
	ModelTurn           *liveModelTurn `json:"modelTurn"`
	OutputTranscription *struct {
		Text string `json:"text"`
	} `json:"outputTranscription"`
	TurnComplete bool `json:"turnComplete"`
	Interrupted  bool `json:"interrupted"`
}

type liveModelTurn struct {
	Parts []struct {
		InlineData *struct {
			Data string `json:"data"`
		} `json:"inlineData"`
	} `json:"parts"`
}
