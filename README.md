# Doc Bot Web (Monolit Go + Telegram Mini App + Supabase pgvector)

Deployment standalone untuk bot dokumen Telegram (`@BotFather`) dengan fitur:
- `/upload` PDF / gambar (Smart Routing + `go-fitz` + `gemini-embedding-001` 768-dim)
- **Hybrid Search RRF (`pgvector` HNSW + `tsvector` GIN)** di Supabase/PostgreSQL
- Dukungan otomatis **Supabase Transaction Pooler (`port 6543`)** via `pgx.QueryExecModeSimpleProtocol`
- Tanya-jawab teks di DM dengan *two-stage reply & edit* + format HTML Telegram
- **Telegram Mini App Voice Call** (`Gemini Live` + `AudioWorklet` + WebSocket `/ws/call`)

## Setup Supabase (`pgvector` + Transaction Pooler)

1. Buka project **Supabase** → **Database → Extensions** → pastikan **`vector`** (`pgvector`) aktif (atau aplikasi akan otomatis menjalankan `CREATE EXTENSION IF NOT EXISTS vector;` saat startup).
2. Di Supabase **Connect → Connection String**, pilih tab **Transaction pooler** (port **`6543`**), lalu salin URI-nya ke `DATABASE_URL` dengan `?sslmode=require`.
   - Kode Go otomatis mendeteksi host `pooler.supabase.com` / port `6543` dan mengaktifkan `SimpleProtocol` sehingga kompatibel penuh dengan `pgx/v5`.

## Deploy ke Railway

1. Push isi folder `ready_deploy/` ini ke repository GitHub baru (atau jalankan `railway up` dari dalam folder `ready_deploy/`).
2. Di menu **Variables** service Go pada Railway, isi:
   - `TELEGRAM_BOT_TOKEN` = token dari `@BotFather`
   - `GEMINI_API_KEY` = API key Google AI Studio
   - `DATABASE_URL` = URI **Supabase Transaction Pooler (:6543)** Anda
3. Aktifkan **Generate Domain** di **Settings → Networking** Railway (`PORT` dan `RAILWAY_PUBLIC_DOMAIN` otomatis terbaca).
4. Pastikan **Replicas = 1** (sudah diatur di `railway.toml`) karena bot memakai long-polling `getUpdates`.
