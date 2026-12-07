package botapi

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRenderHelpScreensAndBackButtons(t *testing.T) {
	webURL := "https://example.onrender.com"

	// Main & Welcome
	wText, wMarkup := renderHelpScreen(helpScreenWelcome, webURL)
	if !strings.Contains(wText, "Selamat Datang") || wMarkup == nil || len(wMarkup.InlineKeyboard) != 2 {
		t.Fatalf("help:welcome tidak valid: %+v", wMarkup)
	}
	if wMarkup.InlineKeyboard[0][0].CallbackData != helpScreenMain {
		t.Fatalf("tombol utama /start harus ke help:main, got %q", wMarkup.InlineKeyboard[0][0].CallbackData)
	}

	mText, mMarkup := renderHelpScreen(helpScreenMain, webURL)
	if !strings.Contains(mText, "Pusat Bantuan") || mMarkup == nil || len(mMarkup.InlineKeyboard) != 3 {
		t.Fatalf("help:main tidak valid: %+v", mMarkup)
	}
	closeRow := mMarkup.InlineKeyboard[2]
	if len(closeRow) != 1 || closeRow[0].CallbackData != helpScreenClose || !strings.Contains(closeRow[0].Text, "❌") {
		t.Fatalf("baris bawah help:main harus tombol tutup menu dengan icon ❌, got %+v", closeRow)
	}

	// All sub-menus must have Back button to help:main and survive SplitAndFormatHTML without double-escaping
	subScreens := []string{helpScreenUpload, helpScreenCall, helpScreenChat, helpScreenDocs}
	for _, sc := range subScreens {
		txt, mk := renderHelpScreen(sc, webURL)
		if txt == "" || mk == nil || len(mk.InlineKeyboard) == 0 {
			t.Fatalf("screen %s kosong", sc)
		}
		lastRow := mk.InlineKeyboard[len(mk.InlineKeyboard)-1]
		if len(lastRow) == 0 || lastRow[0].CallbackData != helpScreenMain {
			t.Fatalf("screen %s harus memiliki tombol kembali ke %s, got %+v", sc, helpScreenMain, lastRow)
		}

		formatted := SplitAndFormatHTML(txt, 3800)
		if len(formatted) != 1 || strings.Contains(formatted[0], "&amp;lt;") || strings.Contains(formatted[0], "&amp;amp;") {
			t.Fatalf("screen %s mengalami double-escaping: %v", sc, formatted)
		}
	}

	// Sub-menu Call must include WebApp button when webURL is provided
	_, callMk := renderHelpScreen(helpScreenCall, webURL)
	if len(callMk.InlineKeyboard) != 2 || callMk.InlineKeyboard[0][0].WebApp == nil {
		t.Fatalf("help:call harus memiliki tombol WebApp saat WEBAPP_URL terisi: %+v", callMk)
	}

	// Unknown screen falls back cleanly to main
	unkText, _ := renderHelpScreen("help:unknown", "")
	if !strings.Contains(unkText, "Pusat Bantuan") {
		t.Fatalf("screen tidak dikenal harus fallback ke main, got %q", unkText)
	}
}

func TestUnmarshalUpdateCallbackQuery(t *testing.T) {
	raw := `{"update_id":10,"callback_query":{"id":"cb123","from":{"id":42,"first_name":"Adi"},"message":{"message_id":99,"chat":{"id":42,"type":"private"}},"data":"help:upload"}}`
	var u Update
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatalf("unmarshal CallbackQuery gagal: %v", err)
	}
	if u.CallbackQuery == nil || u.CallbackQuery.Data != "help:upload" || u.CallbackQuery.Message.MessageID != 99 {
		t.Fatalf("CallbackQuery hasil parse tidak sesuai: %+v", u.CallbackQuery)
	}
}
