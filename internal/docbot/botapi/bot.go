package botapi

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"
	"time"

	"doc-bot-web/internal/docbot"
	"doc-bot-web/internal/docbot/gemini"
	"doc-bot-web/internal/docbot/ingest"
	"doc-bot-web/internal/docbot/store"
)

// Bot runs Telegram Bot API long-polling for multi-user DM chat, /upload, and Mini App call launch.
type Bot struct {
	cfg      *docbot.WebConfig
	api      *Client
	store    *store.Store
	pipeline *ingest.Pipeline
	chat     *gemini.ChatClient
}

// NewBot constructs a @BotFather Bot API runner.
func NewBot(cfg *docbot.WebConfig, st *store.Store, pipe *ingest.Pipeline, chat *gemini.ChatClient) *Bot {
	return &Bot{
		cfg:      cfg,
		api:      NewClient(cfg.BotToken),
		store:    st,
		pipeline: pipe,
		chat:     chat,
	}
}

// Run starts getUpdates long-polling until ctx is cancelled.
func (b *Bot) Run(ctx context.Context) error {
	me, err := b.api.GetMe(ctx)
	if err != nil {
		return fmt.Errorf("botapi getMe gagal: %w", err)
	}
	log.Printf("[DocBotWeb] Bot API aktif sebagai %s (@%s, ID=%d)", me.FirstName, me.Username, me.ID)

	if b.cfg.WebAppURL != "" {
		if err := b.api.SetChatMenuButtonWebApp(ctx, "📞 Call", b.cfg.WebAppURL); err != nil {
			log.Printf("[DocBotWeb] Peringatan setChatMenuButton gagal: %v", err)
		} else {
			log.Printf("[DocBotWeb] Menu button Mini App diset ke %s", b.cfg.WebAppURL)
		}
	} else {
		log.Println("[DocBotWeb] WEBAPP_URL belum diset — tombol Call Mini App tidak dipasang sampai WEBAPP_URL diisi.")
	}

	_ = b.api.SetMyCommands(ctx, []BotCommand{
		{Command: "start", Description: "Mulai & sambutan asisten dokumen"},
		{Command: "help", Description: "Buka pusat bantuan interaktif"},
		{Command: "call", Description: "Panduan & tombol panggilan suara AI"},
		{Command: "docs", Description: "Lihat daftar dokumen tersimpan"},
		{Command: "del", Description: "Hapus dokumen berdasarkan ID"},
		{Command: "reset", Description: "Reset riwayat percakapan DM"},
	})

	var offset int64
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		updates, err := b.api.GetUpdates(ctx, offset, 25)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Printf("[DocBotWeb] getUpdates error: %v", err)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
			continue
		}

		for _, upd := range updates {
			if upd.UpdateID >= offset {
				offset = upd.UpdateID + 1
			}
			if upd.Message != nil {
				b.handleMessage(upd.Message)
			}
			if upd.CallbackQuery != nil {
				go b.handleCallbackQuery(upd.CallbackQuery)
			}
		}
	}
}

// SendFormattedDM sends a formatted message directly to a user's DM chat (called by Mini App Gemini Live tool).
func (b *Bot) SendFormattedDM(ctx context.Context, userID int64, formattedText string) {
	formattedText = strings.TrimSpace(formattedText)
	if formattedText == "" || userID == 0 {
		return
	}
	for _, chunk := range SplitAndFormatHTML(formattedText, 3800) {
		sCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_, err := b.api.SendMessage(sCtx, userID, 0, chunk, "HTML", nil)
		cancel()
		if err != nil {
			log.Printf("[DocBotWeb] Kirim HTML DM ke %d gagal (%v), coba plain text...", userID, err)
			fCtx, fCancel := context.WithTimeout(ctx, 15*time.Second)
			_, _ = b.api.SendMessage(fCtx, userID, 0, formattedText, "", nil)
			fCancel()
			return
		}
	}
}

func (b *Bot) callMarkup() *InlineKeyboardMarkup {
	if strings.TrimSpace(b.cfg.WebAppURL) == "" {
		return nil
	}
	return &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineKeyboardButton{
			{
				{
					Text:   "📞 Mulai Call dengan Dokumen",
					WebApp: &WebAppInfo{URL: b.cfg.WebAppURL},
				},
			},
		},
	}
}

func (b *Bot) handleMessage(msg *Message) {
	if msg.Chat == nil || msg.From == nil || msg.Chat.Type != "private" {
		return
	}
	userID := msg.From.ID
	chatID := msg.Chat.ID

	if msg.Document != nil || len(msg.Photo) > 0 {
		b.handleMedia(userID, chatID, msg)
		return
	}

	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return
	}
	b.handleText(userID, chatID, msg.MessageID, text)
}

func (b *Bot) handleMedia(userID, chatID int64, msg *Message) {
	var fileID, filename string
	var fileSize int64

	if msg.Document != nil {
		fileID = msg.Document.FileID
		filename = msg.Document.FileName
		if filename == "" {
			filename = "document"
		}
		fileSize = msg.Document.FileSize
	} else if len(msg.Photo) > 0 {
		best := msg.Photo[len(msg.Photo)-1]
		fileID = best.FileID
		filename = fmt.Sprintf("photo_%d.jpg", msg.MessageID)
		fileSize = best.FileSize
	}

	isUpload, customTitle := parseUploadCaption(msg.Caption)
	if !isUpload {
		phID := b.startProcessingReply(chatID, msg.MessageID, "⏳ Sedang diproses...")
		go b.finishReply(chatID, msg.MessageID, phID,
			"ℹ️ File tidak disimpan ke database.\nGunakan caption <code>/upload</code> saat mengirim dokumen/foto jika ingin menyimpannya (contoh: <code>/upload Materi Matematika</code>).", nil)
		return
	}

	if fileSize > docbot.MaxUploadBytes {
		phID := b.startProcessingReply(chatID, msg.MessageID, "⏳ Sedang diproses...")
		go b.finishReply(chatID, msg.MessageID, phID,
			fmt.Sprintf("❌ Ukuran file terlalu besar (%.1f MB). Maksimal adalah 15 MB.", float64(fileSize)/(1024*1024)), nil)
		return
	}

	phID := b.startProcessingReply(chatID, msg.MessageID,
		fmt.Sprintf("📥 Dokumen diterima (<code>%s</code>). Sedang diproses...", html.EscapeString(filename)))

	go b.processUpload(userID, chatID, msg.MessageID, phID, fileID, customTitle, filename)
}

func (b *Bot) processUpload(userID, chatID int64, userMsgID, phID int, fileID, customTitle, filename string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	info, err := b.api.GetFile(ctx, fileID)
	if err != nil {
		log.Printf("[DocBotWeb] getFile gagal (%s): %v", filename, err)
		b.finishReply(chatID, userMsgID, phID,
			fmt.Sprintf("❌ Gagal mengambil metadata file <code>%s</code>.", html.EscapeString(filename)), nil)
		return
	}

	data, err := b.api.DownloadFile(ctx, info.FilePath, docbot.MaxUploadBytes)
	if err != nil {
		log.Printf("[DocBotWeb] download file gagal (%s): %v", filename, err)
		b.finishReply(chatID, userMsgID, phID,
			fmt.Sprintf("❌ Gagal mengunduh file <code>%s</code>: %v", html.EscapeString(filename), err), nil)
		return
	}

	res, err := b.pipeline.ProcessBytesForOwner(ctx, userID, customTitle, filename, data)
	if err != nil {
		log.Printf("[DocBotWeb] ingest gagal (%s): %v", filename, err)
		b.finishReply(chatID, userMsgID, phID,
			fmt.Sprintf("❌ Gagal memproses dokumen <code>%s</code>. Pastikan PDF/gambar valid atau coba sebentar lagi.", html.EscapeString(filename)), nil)
		return
	}

	if res.CacheHit {
		b.finishReply(chatID, userMsgID, phID, fmt.Sprintf(
			"✅ <b>Dokumen sudah ada di database (Cache Hit)!</b>\n• ID: <code>%d</code>\n• Judul: <b>%s</b>\n• Halaman: %d | Bagian: %d\n\nSilakan tanya di chat atau klik tombol di bawah untuk Call.",
			res.DocumentID, html.EscapeString(res.Title), res.TotalPages, res.ChunkCount,
		), b.callMarkup())
		return
	}

	b.finishReply(chatID, userMsgID, phID, fmt.Sprintf(
		"✅ <b>Dokumen siap digunakan!</b>\n• ID: <code>%d</code>\n• Judul: <b>%s</b>\n• Total Halaman: %d (%s)\n• Tersimpan: %d bagian\n\nSilakan tanya langsung di chat atau klik tombol di bawah untuk Call suara.",
		res.DocumentID, html.EscapeString(res.Title), res.TotalPages, html.EscapeString(res.RouteSummary), res.ChunkCount,
	), b.callMarkup())
}

func (b *Bot) handleText(userID, chatID int64, userMsgID int, text string) {
	phID := b.startProcessingReply(chatID, userMsgID, "⏳ Sedang diproses...")
	lower := strings.ToLower(text)

	switch {
	case lower == "/start":
		text, markup := renderHelpScreen(helpScreenWelcome, b.cfg.WebAppURL)
		go b.finishReply(chatID, userMsgID, phID, text, markup)
		return

	case lower == "/help":
		text, markup := renderHelpScreen(helpScreenMain, b.cfg.WebAppURL)
		go b.finishReply(chatID, userMsgID, phID, text, markup)
		return

	case lower == "/call":
		text, markup := renderHelpScreen(helpScreenCall, b.cfg.WebAppURL)
		go b.finishReply(chatID, userMsgID, phID, text, markup)
		return

	case lower == "/upload" || strings.HasPrefix(lower, "/upload "):
		go b.finishReply(chatID, userMsgID, phID, "📎 Lampirkan file dokumen (PDF/gambar) bersamaan dengan caption <code>/upload</code>.", nil)
		return

	case lower == "/docs":
		go b.replyDocsList(userID, chatID, userMsgID, phID)
		return

	case strings.HasPrefix(lower, "/del ") || strings.HasPrefix(lower, "/delete "):
		fields := strings.Fields(text)
		if len(fields) < 2 {
			go b.finishReply(chatID, userMsgID, phID, "Gunakan format: <code>/del &lt;id_dokumen&gt;</code>", nil)
			return
		}
		id, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || id <= 0 {
			go b.finishReply(chatID, userMsgID, phID, "ID dokumen tidak valid.", nil)
			return
		}
		go b.replyDeleteDoc(userID, chatID, userMsgID, phID, id)
		return

	case lower == "/reset":
		b.chat.ResetHistoryForUser(userID)
		go b.finishReply(chatID, userMsgID, phID, "🔄 Riwayat percakapan Anda telah direset.", nil)
		return
	}

	go func() {
		qCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()

		reply, err := b.chat.AskForUser(qCtx, userID, text)
		if err != nil {
			log.Printf("[DocBotWeb] Chat error (user=%d msg=%d): %v", userID, userMsgID, err)
			msgText := "⚠️ Maaf, terjadi kendala saat memproses pertanyaan Anda. Silakan coba lagi sebentar lagi."
			if errors.Is(err, gemini.ErrUpstreamBusy) {
				msgText = "⚠️ Server AI sedang sibuk sementara (503/429). Silakan coba kirim ulang pertanyaan Anda sebentar lagi."
			}
			b.finishReply(chatID, userMsgID, phID, msgText, nil)
			return
		}
		b.finishReply(chatID, userMsgID, phID, reply, nil)
	}()
}

func (b *Bot) replyDocsList(userID, chatID int64, userMsgID, phID int) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	docs, err := b.store.ListDocumentsForOwner(ctx, userID)
	if err != nil {
		log.Printf("[DocBotWeb] ListDocuments error: %v", err)
		b.finishReply(chatID, userMsgID, phID, "❌ Gagal mengambil daftar dokumen.", nil)
		return
	}
	if len(docs) == 0 {
		b.finishReply(chatID, userMsgID, phID, "📭 Anda belum memiliki dokumen tersimpan. Kirim PDF/gambar dengan caption <code>/upload</code>.", nil)
		return
	}

	var sb strings.Builder
	sb.WriteString("📚 <b>Dokumen Tersimpan Anda:</b>\n\n")
	for _, d := range docs {
		badge := "✅"
		if d.Status == store.StatusProcessing {
			badge = "⏳"
		} else if d.Status == store.StatusFailed {
			badge = "❌"
		}
		fmt.Fprintf(&sb, "%s [<code>%d</code>] <b>%s</b> (<code>%s</code>)\n    %d hal • %d bagian\n",
			badge, d.ID, html.EscapeString(d.Title), html.EscapeString(d.Filename), d.TotalPages, d.ChunkCount)
	}
	b.finishReply(chatID, userMsgID, phID, sb.String(), b.callMarkup())
}

func (b *Bot) replyDeleteDoc(userID, chatID int64, userMsgID, phID int, id int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	deleted, err := b.store.DeleteDocumentForOwner(ctx, id, userID)
	if err != nil {
		log.Printf("[DocBotWeb] DeleteDocument #%d error: %v", id, err)
		b.finishReply(chatID, userMsgID, phID, fmt.Sprintf("❌ Gagal menghapus dokumen #%d.", id), nil)
		return
	}
	if !deleted {
		b.finishReply(chatID, userMsgID, phID, fmt.Sprintf("ℹ️ Dokumen #%d tidak ditemukan.", id), nil)
		return
	}
	b.finishReply(chatID, userMsgID, phID, fmt.Sprintf("🗑 Dokumen #%d berhasil dihapus.", id), nil)
}

func (b *Bot) handleCallbackQuery(cb *CallbackQuery) {
	if cb == nil || cb.Message == nil || cb.Message.Chat == nil {
		return
	}
	if cb.Message.Chat.Type != "private" {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Silence Telegram's button loading spinner immediately
	if err := b.api.AnswerCallbackQuery(ctx, cb.ID); err != nil {
		log.Printf("[DocBotWeb] answerCallbackQuery error: %v", err)
	}

	if !strings.HasPrefix(cb.Data, "help:") {
		return
	}

	if cb.Data == helpScreenClose {
		if err := b.api.DeleteMessage(ctx, cb.Message.Chat.ID, cb.Message.MessageID); err != nil {
			log.Printf("[DocBotWeb] Hapus menu help gagal (%v), fallback edit teks...", err)
			_ = b.api.EditMessageText(ctx, cb.Message.Chat.ID, cb.Message.MessageID, "✅ <i>Menu bantuan ditutup.</i>", "HTML", nil)
		}
		return
	}

	rawText, markup := renderHelpScreen(cb.Data, b.cfg.WebAppURL)
	chunks := SplitAndFormatHTML(rawText, 3800)
	if len(chunks) == 0 {
		return
	}

	err := b.api.EditMessageText(ctx, cb.Message.Chat.ID, cb.Message.MessageID, chunks[0], "HTML", markup)
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "message is not modified") {
		log.Printf("[DocBotWeb] Edit menu help (%s) gagal: %v", cb.Data, err)
	}
}

func (b *Bot) startProcessingReply(chatID int64, userMsgID int, htmlText string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	msgID, err := b.api.SendMessage(ctx, chatID, userMsgID, htmlText, "HTML", nil)
	if err != nil {
		log.Printf("[DocBotWeb] Stage-1 reply gagal (%v), coba plain...", err)
		msgID, _ = b.api.SendMessage(ctx, chatID, 0, htmlText, "", nil)
	}
	return msgID
}

func (b *Bot) finishReply(chatID int64, userMsgID, phID int, finalText string, markup *InlineKeyboardMarkup) {
	chunks := SplitAndFormatHTML(finalText, 3800)
	if len(chunks) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	first := chunks[0]
	rest := chunks[1:]

	if phID > 0 {
		err := b.api.EditMessageText(ctx, chatID, phID, first, "HTML", markup)
		if err != nil && strings.Contains(err.Error(), "can't parse entities") {
			err = b.api.EditMessageText(ctx, chatID, phID, first, "", markup)
		}
		if err == nil || strings.Contains(err.Error(), "message is not modified") {
			for idx, extra := range rest {
				var m *InlineKeyboardMarkup
				if idx == len(rest)-1 {
					m = markup
				}
				b.sendWithReplyFallback(ctx, chatID, userMsgID, extra, m)
			}
			return
		}
		log.Printf("[DocBotWeb] Edit pesan #%d gagal (%v), fallback kirim pesan baru...", phID, err)
	}

	for idx, chunk := range chunks {
		var m *InlineKeyboardMarkup
		if idx == len(chunks)-1 {
			m = markup
		}
		b.sendWithReplyFallback(ctx, chatID, userMsgID, chunk, m)
	}
}

func (b *Bot) sendWithReplyFallback(ctx context.Context, chatID int64, replyMsgID int, htmlText string, markup *InlineKeyboardMarkup) {
	if _, err := b.api.SendMessage(ctx, chatID, replyMsgID, htmlText, "HTML", markup); err == nil {
		return
	}
	if _, err := b.api.SendMessage(ctx, chatID, 0, htmlText, "HTML", markup); err == nil {
		return
	}
	_, _ = b.api.SendMessage(ctx, chatID, 0, htmlText, "", markup)
}

func parseUploadCaption(caption string) (bool, string) {
	trimmed := strings.TrimSpace(caption)
	if trimmed == "" {
		return false, ""
	}
	fields := strings.Fields(trimmed)
	cmd := strings.ToLower(fields[0])
	if cmd == "/upload" || strings.HasPrefix(cmd, "/upload@") {
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))
		return true, rest
	}
	return false, ""
}
