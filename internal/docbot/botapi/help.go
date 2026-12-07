package botapi

import "strings"

const (
	helpScreenWelcome = "help:welcome"
	helpScreenMain    = "help:main"
	helpScreenUpload  = "help:upload"
	helpScreenCall    = "help:call"
	helpScreenChat    = "help:chat"
	helpScreenDocs    = "help:docs"
	helpScreenClose   = "help:close"
)

func renderHelpScreen(screen, webAppURL string) (string, *InlineKeyboardMarkup) {
	webURL := strings.TrimSpace(webAppURL)

	backRow := []InlineKeyboardButton{
		{Text: "⬅️ Kembali ke Menu", CallbackData: helpScreenMain},
	}

	switch screen {
	case helpScreenWelcome:
		text := "👋 <b>Selamat Datang di Asisten Dokumen!</b>\n\n" +
			"Saya siap membantu Anda memahami materi PDF maupun catatan foto lewat <b>chat teks</b> atau <b>panggilan suara real-time</b>.\n\n" +
			"Tekan <b>Buka Menu Help</b> untuk melihat panduan fitur lengkap, atau langsung mulai panggilan suara di bawah."
		rows := [][]InlineKeyboardButton{
			{{Text: "📖 Buka Menu Help", CallbackData: helpScreenMain}},
		}
		if webURL != "" {
			rows = append(rows, []InlineKeyboardButton{
				{Text: "📞 Mulai Call Sekarang", WebApp: &WebAppInfo{URL: webURL}},
			})
		}
		return text, &InlineKeyboardMarkup{InlineKeyboard: rows}

	case helpScreenUpload:
		text := "📤 <b>Panduan Upload Dokumen</b>\n\n" +
			"Kirim file ke chat ini dengan caption <code>/upload</code> agar diproses dan disimpan ke database pribadi Anda.\n\n" +
			"<b>Format yang didukung:</b>\n" +
			"• PDF (teks digital maupun hasil scan)\n" +
			"• Gambar: JPG, PNG, WEBP (foto catatan atau papan tulis)\n" +
			"• Batas ukuran: maksimal <b>15 MB</b>\n\n" +
			"<b>Contoh penggunaan:</b>\n" +
			"Kirim file lalu isi caption:\n" +
			"<code>/upload Materi Matematika Kelas 3</code>\n\n" +
			"<blockquote>⚠️ File yang dikirim tanpa caption /upload tidak akan disimpan ke database.</blockquote>"
		return text, &InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{backRow}}

	case helpScreenCall:
		text := "📞 <b>Panduan Voice Call AI (Mini App)</b>\n\n" +
			"Diskusikan isi dokumen lewat suara secara real-time melalui layar panggilan Telegram.\n\n" +
			"<b>Cara memulai:</b>\n" +
			"1. Pastikan minimal 1 dokumen sudah di-<code>/upload</code>.\n" +
			"2. Tekan tombol <b>📞 Mulai Call Sekarang</b> atau ketik <code>/call</code>.\n" +
			"3. Izinkan mikrofon — Anda bisa langsung berbicara tanpa kata panggilan.\n\n" +
			"<b>Kontrol di layar panggilan:</b>\n" +
			"• <b>Mic</b> — buka/tutup mikrofon kapan saja\n" +
			"• <b>Akhiri</b> — tutup panggilan dan kembali ke chat\n" +
			"• <b>Catatan otomatis</b> — contoh soal, rumus, atau kode penting dikirim ke chat ini saat diperlukan"
		var rows [][]InlineKeyboardButton
		if webURL != "" {
			rows = append(rows, []InlineKeyboardButton{
				{Text: "📞 Mulai Call Sekarang", WebApp: &WebAppInfo{URL: webURL}},
			})
		}
		rows = append(rows, backRow)
		return text, &InlineKeyboardMarkup{InlineKeyboard: rows}

	case helpScreenChat:
		text := "💬 <b>Panduan Chat dan Tanya Dokumen</b>\n\n" +
			"Cukup ketik pertanyaan langsung di chat ini tanpa perintah apa pun.\n\n" +
			"<b>Contoh pertanyaan:</b>\n" +
			"• <i>Jelaskan materi pecahan senilai di halaman 3</i>\n" +
			"• <i>Buatkan 3 contoh soal latihan dari bab 2</i>\n" +
			"• <i>Ringkas poin utama dokumen terakhir</i>\n\n" +
			"<b>Tips:</b>\n" +
			"• Gunakan <code>/reset</code> jika ingin membersihkan riwayat obrolan saat berpindah topik."
		return text, &InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{backRow}}

	case helpScreenDocs:
		text := "📚 <b>Panduan Kelola Dokumen</b>\n\n" +
			"Gunakan perintah berikut untuk mengatur materi tersimpan Anda:\n\n" +
			"• <code>/docs</code> — lihat daftar dokumen (ID, judul, jumlah halaman dan bagian)\n" +
			"• <code>/del &lt;id&gt;</code> — hapus dokumen tertentu (contoh: <code>/del 12</code>)\n" +
			"• <code>/reset</code> — bersihkan memori percakapan DM\n\n" +
			"<blockquote>Seluruh dokumen yang Anda unggah terisolasi khusus untuk akun Telegram Anda sendiri.</blockquote>"
		return text, &InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{backRow}}

	default: // helpScreenMain
		text := "📚 <b>Pusat Bantuan — Asisten Dokumen</b>\n\n" +
			"Pilih kategori di bawah untuk melihat panduan lengkap setiap fitur:\n\n" +
			"• 📤 <b>Upload Dokumen</b> — simpan PDF dan foto ke database\n" +
			"• 📞 <b>Voice Call AI</b> — diskusi suara real-time (Mini App)\n" +
			"• 💬 <b>Chat dan Tanya</b> — tips bertanya langsung di DM\n" +
			"• 📚 <b>Kelola Dokumen</b> — cek daftar dan hapus file"
		rows := [][]InlineKeyboardButton{
			{
				{Text: "📤 Upload Dokumen", CallbackData: helpScreenUpload},
				{Text: "📞 Voice Call AI", CallbackData: helpScreenCall},
			},
			{
				{Text: "💬 Chat & Tanya", CallbackData: helpScreenChat},
				{Text: "📚 Kelola Dokumen", CallbackData: helpScreenDocs},
			},
			{
				{Text: "❌ Tutup Menu", CallbackData: helpScreenClose},
			},
		}
		return text, &InlineKeyboardMarkup{InlineKeyboard: rows}
	}
}
