package docbot

import "testing"

func TestBuildModelChainDeduplicatesAndOrders(t *testing.T) {
	chain := BuildModelChain("gemma-4-26b-a4b-it", "gemini-3.1-flash-lite")
	want := []string{
		"gemma-4-26b-a4b-it",
		"gemini-3.1-flash-lite",
		"gemini-3.5-flash-lite",
		"gemma-4-31b-it",
	}
	if len(chain) != len(want) {
		t.Fatalf("chain len = %d (%v), want %d (%v)", len(chain), chain, len(want), want)
	}
	for i := range want {
		if chain[i] != want[i] {
			t.Fatalf("chain[%d] = %q, want %q", i, chain[i], want[i])
		}
	}
}

func TestLoadWebConfigRailwayEnv(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "123:test")
	t.Setenv("DATABASE_URL", "postgres://u:p@localhost:5432/db")
	t.Setenv("GEMINI_API_KEY", "test-key")
	t.Setenv("PORT", "9090")
	t.Setenv("RAILWAY_PUBLIC_DOMAIN", "myapp.up.railway.app")
	t.Setenv("WEBAPP_LISTEN_ADDR", "")
	t.Setenv("WEBAPP_URL", "")

	cfg, err := LoadWebConfig("", "", "", "")
	if err != nil {
		t.Fatalf("LoadWebConfig gagal: %v", err)
	}
	if cfg.ListenAddr != ":9090" {
		t.Fatalf("ListenAddr = %q, want :9090", cfg.ListenAddr)
	}
	if cfg.WebAppURL != "https://myapp.up.railway.app" {
		t.Fatalf("WebAppURL = %q, want https://myapp.up.railway.app", cfg.WebAppURL)
	}
}

func TestLoadWebConfigRenderEnv(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "123:test")
	t.Setenv("DATABASE_URL", "postgres://u:p@localhost:5432/db")
	t.Setenv("GEMINI_API_KEY", "test-key")
	t.Setenv("PORT", "10000")
	t.Setenv("RENDER_EXTERNAL_URL", "https://doc-bot-web.onrender.com")
	t.Setenv("RAILWAY_PUBLIC_DOMAIN", "")
	t.Setenv("WEBAPP_LISTEN_ADDR", "")
	t.Setenv("WEBAPP_URL", "")

	cfg, err := LoadWebConfig("", "", "", "")
	if err != nil {
		t.Fatalf("LoadWebConfig gagal: %v", err)
	}
	if cfg.ListenAddr != ":10000" {
		t.Fatalf("ListenAddr = %q, want :10000", cfg.ListenAddr)
	}
	if cfg.WebAppURL != "https://doc-bot-web.onrender.com" {
		t.Fatalf("WebAppURL = %q, want https://doc-bot-web.onrender.com", cfg.WebAppURL)
	}
}
