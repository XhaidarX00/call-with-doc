package webapp

import (
	"context"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"sync"
	"time"

	"doc-bot-web/internal/docbot"
	"doc-bot-web/internal/docbot/botapi"
	"doc-bot-web/internal/docbot/gemini"
	"doc-bot-web/internal/docbot/store"

	"github.com/coder/websocket"
)

// Server serves the embedded Telegram Mini App UI and bridges WebSocket audio to Gemini Live.
type Server struct {
	cfg      *docbot.WebConfig
	store    *store.Store
	bot      *botapi.Bot
	embedder *gemini.Embedder
}

// NewServer constructs the monolithic Mini App HTTP/WebSocket server.
func NewServer(cfg *docbot.WebConfig, st *store.Store, bot *botapi.Bot) *Server {
	return &Server{
		cfg:      cfg,
		store:    st,
		bot:      bot,
		embedder: gemini.NewEmbedder(cfg.GeminiAPIKey),
	}
}

// Handler returns the HTTP mux serving /, /static/*, /healthz, and /ws/call.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	staticSub, err := fs.Sub(StaticFS, "static")
	if err != nil {
		panic(err)
	}

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticSub))))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		data, err := fs.ReadFile(staticSub, "index.html")
		if err != nil {
			http.Error(w, "UI unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
	})

	mux.HandleFunc("/ws/call", s.handleCallWS)
	return mux
}

func (s *Server) handleCallWS(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		log.Printf("[DocBotWebWS] Accept gagal: %v", err)
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "closed")
	conn.SetReadLimit(2 * 1024 * 1024)

	var writeMu sync.Mutex
	sendJSON := func(ctx context.Context, payload any) {
		b, err := json.Marshal(payload)
		if err != nil {
			return
		}
		wCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		writeMu.Lock()
		_ = conn.Write(wCtx, websocket.MessageText, b)
		writeMu.Unlock()
	}
	sendBinary := func(ctx context.Context, pcm []byte) {
		if len(pcm) == 0 {
			return
		}
		wCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		writeMu.Lock()
		_ = conn.Write(wCtx, websocket.MessageBinary, pcm)
		writeMu.Unlock()
	}

	// Step 1: Authenticate first JSON frame containing Telegram WebApp.initData
	authCtx, authCancel := context.WithTimeout(r.Context(), 10*time.Second)
	typ, rawAuth, err := conn.Read(authCtx)
	authCancel()
	if err != nil || typ != websocket.MessageText {
		sendJSON(r.Context(), map[string]string{"type": "error", "message": "Autentikasi WebSocket gagal"})
		return
	}

	var authReq struct {
		Type     string `json:"type"`
		InitData string `json:"initData"`
	}
	if err := json.Unmarshal(rawAuth, &authReq); err != nil || authReq.Type != "auth" {
		sendJSON(r.Context(), map[string]string{"type": "error", "message": "Payload auth tidak valid"})
		return
	}

	user, err := ValidateInitData(authReq.InitData, s.cfg.BotToken, 24*time.Hour)
	if err != nil {
		log.Printf("[DocBotWebWS] Auth initData ditolak: %v", err)
		sendJSON(r.Context(), map[string]string{"type": "error", "message": err.Error()})
		return
	}

	callCtx, callCancel := context.WithCancel(r.Context())
	defer callCancel()

	log.Printf("[DocBotWebWS] Sesi call dimulai: user=%d (%s)", user.ID, user.FirstName)

	live := gemini.NewLiveSession(
		s.cfg.GeminiAPIKey,
		s.cfg.LiveModel,
		s.cfg.LiveVoice,
		s.store,
		gemini.LiveCallbacks{
			OnAudioChunk: func(pcm24k []byte) {
				sendBinary(callCtx, pcm24k)
			},
			OnInterrupted: func() {
				sendJSON(callCtx, map[string]string{"type": "interrupted"})
			},
			OnHybridText: func(formattedText string) {
				sendJSON(callCtx, map[string]string{"type": "toast", "text": "ðŸ“ Catatan dikirim ke chat"})
				if s.bot != nil {
					s.bot.SendFormattedDM(callCtx, user.ID, formattedText)
				}
			},
		},
	)
	live.SetOwnerUserID(user.ID)
	live.SetEmbedder(s.embedder)

	go live.Run(callCtx)
	sendJSON(callCtx, map[string]any{"type": "ready", "user_id": user.ID})
	go live.SendGreeting(callCtx, "Panggilan suara Mini App baru saja tersambung. Sapa user dengan singkat dan ramah dalam 1 kalimat bahwa kamu siap membahas materi dokumennya.")

	// Step 2: Stream incoming 16kHz PCM frames & control messages
	for {
		msgType, data, err := conn.Read(callCtx)
		if err != nil {
			break
		}
		if msgType == websocket.MessageBinary {
			if len(data) > 0 {
				live.SendAudioRealtime(callCtx, data)
			}
			continue
		}

		var ctrl struct {
			Type  string `json:"type"`
			Muted bool   `json:"muted"`
		}
		if json.Unmarshal(data, &ctrl) == nil {
			if ctrl.Type == "end" {
				break
			}
		}
	}

	log.Printf("[DocBotWebWS] Sesi call selesai: user=%d", user.ID)
}
