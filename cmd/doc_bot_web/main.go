package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"doc-bot-web/internal/docbot"
	"doc-bot-web/internal/docbot/botapi"
	"doc-bot-web/internal/docbot/gemini"
	"doc-bot-web/internal/docbot/ingest"
	"doc-bot-web/internal/docbot/store"
	"doc-bot-web/internal/docbot/webapp"
)

func main() {
	envFlag := flag.String("env", ".env", "Path file .env")
	listenFlag := flag.String("listen", "", "Alamat listen HTTP/WebSocket (default :8080)")
	tokenFlag := flag.String("token", "", "Override TELEGRAM_BOT_TOKEN dari @BotFather")
	urlFlag := flag.String("webapp-url", "", "Override WEBAPP_URL HTTPS publik untuk tombol Mini App")
	flag.Parse()

	cfg, err := docbot.LoadWebConfig(*envFlag, *listenFlag, *tokenFlag, *urlFlag)
	if err != nil {
		log.Fatalf("[DocBotWeb] Konfigurasi gagal: %v", err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	dbCtx, dbCancel := context.WithTimeout(ctx, 10*time.Second)
	st, err := store.New(dbCtx, cfg.DatabaseURL)
	dbCancel()
	if err != nil {
		log.Fatalf("[DocBotWeb] PostgreSQL gagal: %v", err)
	}
	defer st.Close()
	log.Println("[DocBotWeb] Terhubung ke PostgreSQL (tsvector + GIN siap).")

	textChain := docbot.BuildModelChain(cfg.FastTextModel, cfg.FallbackModel)
	visionChain := docbot.BuildModelChain(cfg.VisionModel, cfg.FallbackModel)
	chatChain := docbot.BuildModelChain(cfg.ChatModel, cfg.FallbackModel)

	extractor := ingest.NewGeminiExtractor(cfg.GeminiAPIKey, textChain, visionChain)
	embedder := gemini.NewEmbedder(cfg.GeminiAPIKey)
	pipeline := ingest.NewPipeline(st, extractor, cfg.PipelineVersion, docbot.MaxPDFPages)
	pipeline.SetEmbedder(embedder)
	chatClient := gemini.NewChatClient(cfg.GeminiAPIKey, chatChain, st)
	chatClient.SetEmbedder(embedder)

	bot := botapi.NewBot(cfg, st, pipeline, chatClient)
	srv := webapp.NewServer(cfg, st, bot)

	httpServer := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		log.Printf("[DocBotWeb] Monolit HTTP + Mini App listening on %s", cfg.ListenAddr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[DocBotWeb] HTTP server error: %v", err)
			cancel()
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := bot.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("[DocBotWeb] Bot API error: %v", err)
			cancel()
		}
	}()

	if strings.TrimSpace(cfg.WebAppURL) != "" && !strings.EqualFold(strings.TrimSpace(os.Getenv("DISABLE_SELF_PING")), "true") {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runSelfKeepalive(ctx, cfg.WebAppURL)
		}()
	}

	<-ctx.Done()

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = httpServer.Shutdown(shutCtx)
	shutCancel()

	wg.Wait()
	log.Println("[DocBotWeb] Shutdown selesai.")
}

func runSelfKeepalive(ctx context.Context, baseURL string) {
	interval := 10 * time.Minute
	if raw := strings.TrimSpace(os.Getenv("SELF_PING_INTERVAL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= 1*time.Minute {
			interval = d
		}
	}

	healthURL := strings.TrimRight(strings.TrimSpace(baseURL), "/") + "/healthz"
	client := &http.Client{Timeout: 10 * time.Second}
	log.Printf("[DocBotWeb] Self-ping keepalive aktif setiap %v -> %s", interval, healthURL)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			req, err := http.NewRequestWithContext(pCtx, http.MethodGet, healthURL, nil)
			if err == nil {
				resp, err := client.Do(req)
				if err != nil {
					log.Printf("[DocBotWeb] Self-ping gagal: %v", err)
				} else {
					_ = resp.Body.Close()
					if resp.StatusCode >= 400 {
						log.Printf("[DocBotWeb] Self-ping status HTTP %d", resp.StatusCode)
					}
				}
			}
			cancel()
		}
	}
}
