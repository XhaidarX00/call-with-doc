package docbot

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	DefaultAppID   = 24215560
	DefaultAppHash = "f6d55a726fc91c6fbd4d2bca84f9256f"
	DefaultAdminID = int64(2099942562)

	DefaultLiveModel       = "models/gemini-3.8-live"
	DefaultLiveVoice       = "Aoede"
	DefaultFastTextModel   = "gemini-3.5-flash-lite"
	DefaultVisionModel     = "gemini-3.5-flash-lite"
	DefaultChatModel       = "gemini-3.5-flash-lite"
	DefaultFallbackModel   = "gemma-4-26b-a4b-it"
	DefaultPipelineVersion = "v1"

	MaxUploadBytes = 15 * 1024 * 1024 // 15 MB
	MaxPDFPages    = 100
)

// DefaultModelChain defines the ordered fallback sequence for text/vision/chat calls.
var DefaultModelChain = []string{
	"gemini-3.5-flash-lite",
	"gemini-3.1-flash-lite",
	"gemma-4-26b-a4b-it",
	"gemma-4-31b-it",
}

// BuildModelChain builds a deduplicated ordered slice starting with primary, then secondary,
// followed by DefaultModelChain.
func BuildModelChain(primary, secondary string) []string {
	seen := make(map[string]struct{}, len(DefaultModelChain)+2)
	out := make([]string, 0, len(DefaultModelChain)+2)
	add := func(m string) {
		m = strings.TrimSpace(strings.TrimPrefix(m, "models/"))
		if m == "" {
			return
		}
		if _, ok := seen[m]; ok {
			return
		}
		seen[m] = struct{}{}
		out = append(out, m)
	}
	add(primary)
	add(secondary)
	for _, m := range DefaultModelChain {
		add(m)
	}
	return out
}

// Config holds runtime settings for the isolated docbot service.
type Config struct {
	AppID           int
	AppHash         string
	AdminID         int64
	SessionPath     string
	DatabaseURL     string
	GeminiAPIKey    string
	LiveModel       string
	LiveVoice       string
	FastTextModel   string
	VisionModel     string
	ChatModel       string
	FallbackModel   string
	PipelineVersion string
}

// LoadConfig loads environment variables (optionally from .env) and applies CLI overrides.
func LoadConfig(envPath, sessionOverride string, adminOverride int64) (*Config, error) {
	if envPath != "" {
		loadDotEnv(envPath)
	}

	appID := DefaultAppID
	if v := strings.TrimSpace(os.Getenv("TG_APP_ID")); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			appID = parsed
		}
	}

	appHash := strings.TrimSpace(os.Getenv("TG_APP_HASH"))
	if appHash == "" {
		appHash = DefaultAppHash
	}

	adminID := adminOverride
	if adminID == 0 {
		if v := strings.TrimSpace(os.Getenv("TG_ADMIN_ID")); v != "" {
			if parsed, err := strconv.ParseInt(v, 10, 64); err == nil && parsed > 0 {
				adminID = parsed
			}
		}
	}
	if adminID == 0 {
		adminID = DefaultAdminID
	}

	sessionPath := strings.TrimSpace(sessionOverride)
	if sessionPath == "" {
		sessionPath = strings.TrimSpace(os.Getenv("DOCBOT_SESSION_FILE"))
	}
	if sessionPath == "" {
		sessionPath = filepath.Join("sessions", "accounts_meta.json")
	}

	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dbURL == "" {
		return nil, errors.New("DATABASE_URL belum diset di environment/.env")
	}

	geminiKey := strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))
	if geminiKey == "" {
		return nil, errors.New("GEMINI_API_KEY belum diset di environment/.env")
	}

	if _, err := os.Stat(sessionPath); err != nil {
		return nil, fmt.Errorf("file session %q tidak ditemukan: %w", sessionPath, err)
	}

	return &Config{
		AppID:           appID,
		AppHash:         appHash,
		AdminID:         adminID,
		SessionPath:     sessionPath,
		DatabaseURL:     dbURL,
		GeminiAPIKey:    geminiKey,
		LiveModel:       envOrDefault("DOCBOT_LIVE_MODEL", DefaultLiveModel),
		LiveVoice:       envOrDefault("DOCBOT_LIVE_VOICE", DefaultLiveVoice),
		FastTextModel:   envOrDefault("DOCBOT_TEXT_MODEL", DefaultFastTextModel),
		VisionModel:     envOrDefault("DOCBOT_VISION_MODEL", DefaultVisionModel),
		ChatModel:       envOrDefault("DOCBOT_CHAT_MODEL", DefaultChatModel),
		FallbackModel:   envOrDefault("DOCBOT_FALLBACK_MODEL", DefaultFallbackModel),
		PipelineVersion: DefaultPipelineVersion,
	}, nil
}

// WebConfig holds runtime settings for the monolithic Bot API + Mini App server (cmd/doc_bot_web).
type WebConfig struct {
	BotToken        string
	WebAppURL       string
	ListenAddr      string
	DatabaseURL     string
	GeminiAPIKey    string
	LiveModel       string
	LiveVoice       string
	FastTextModel   string
	VisionModel     string
	ChatModel       string
	FallbackModel   string
	PipelineVersion string
}

// LoadWebConfig loads settings for the monolithic @BotFather + Telegram Mini App server.
func LoadWebConfig(envPath, listenOverride, tokenOverride, urlOverride string) (*WebConfig, error) {
	if envPath != "" {
		loadDotEnv(envPath)
	}

	token := strings.TrimSpace(tokenOverride)
	if token == "" {
		token = strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
	}
	if token == "" {
		return nil, errors.New("TELEGRAM_BOT_TOKEN belum diset di environment/.env")
	}

	webURL := strings.TrimSpace(urlOverride)
	if webURL == "" {
		webURL = strings.TrimSpace(os.Getenv("WEBAPP_URL"))
	}
	if webURL == "" {
		if domain := strings.TrimSpace(os.Getenv("RAILWAY_PUBLIC_DOMAIN")); domain != "" {
			if strings.HasPrefix(domain, "http://") || strings.HasPrefix(domain, "https://") {
				webURL = domain
			} else {
				webURL = "https://" + domain
			}
		} else if renderURL := strings.TrimSpace(os.Getenv("RENDER_EXTERNAL_URL")); renderURL != "" {
			if strings.HasPrefix(renderURL, "http://") || strings.HasPrefix(renderURL, "https://") {
				webURL = renderURL
			} else {
				webURL = "https://" + renderURL
			}
		}
	}

	listen := strings.TrimSpace(listenOverride)
	if listen == "" {
		listen = strings.TrimSpace(os.Getenv("WEBAPP_LISTEN_ADDR"))
	}
	if listen == "" {
		if port := strings.TrimSpace(os.Getenv("PORT")); port != "" {
			listen = ":" + strings.TrimPrefix(port, ":")
		}
	}
	if listen == "" {
		listen = ":8080"
	}

	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dbURL == "" {
		return nil, errors.New("DATABASE_URL belum diset di environment/.env")
	}

	geminiKey := strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))
	if geminiKey == "" {
		return nil, errors.New("GEMINI_API_KEY belum diset di environment/.env")
	}

	return &WebConfig{
		BotToken:        token,
		WebAppURL:       webURL,
		ListenAddr:      listen,
		DatabaseURL:     dbURL,
		GeminiAPIKey:    geminiKey,
		LiveModel:       envOrDefault("DOCBOT_LIVE_MODEL", DefaultLiveModel),
		LiveVoice:       envOrDefault("DOCBOT_LIVE_VOICE", DefaultLiveVoice),
		FastTextModel:   envOrDefault("DOCBOT_TEXT_MODEL", DefaultFastTextModel),
		VisionModel:     envOrDefault("DOCBOT_VISION_MODEL", DefaultVisionModel),
		ChatModel:       envOrDefault("DOCBOT_CHAT_MODEL", DefaultChatModel),
		FallbackModel:   envOrDefault("DOCBOT_FALLBACK_MODEL", DefaultFallbackModel),
		PipelineVersion: DefaultPipelineVersion,
	}, nil
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		if k != "" && os.Getenv(k) == "" {
			_ = os.Setenv(k, v)
		}
	}
}
