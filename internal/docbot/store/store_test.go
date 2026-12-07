package store

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPostgresStoreAndFTSSearch(t *testing.T) {
	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dbURL == "" {
		dbURL = "postgres://postgres:qwerty123@127.0.0.1:5432/telegram?sslmode=disable"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	st, err := New(ctx, dbURL)
	if err != nil {
		t.Skipf("PostgreSQL lokal tidak terjangkau: %v", err)
	}
	defer st.Close()

	sha := "test_sha256_docbot_unit_verify"
	acq, err := st.TryAcquire(ctx, sha, "v_test", "Matematika Uji", "uji.pdf", "application/pdf")
	if err != nil {
		t.Fatalf("TryAcquire gagal: %v", err)
	}
	if !acq.Owned {
		t.Fatalf("TryAcquire seharusnya owned=true untuk record uji baru")
	}
	docID := acq.Existing.ID
	defer func() {
		_, _ = st.DeleteDocument(context.Background(), docID)
	}()

	chunks := []ChunkInput{
		{
			ChunkIndex: 0,
			PageStart:  1,
			PageEnd:    1,
			Heading:    "Bab 1 > Pecahan Sederhana",
			Content:    "Pecahan senilai dari satu per dua adalah dua per empat.",
		},
		{
			ChunkIndex: 1,
			PageStart:  2,
			PageEnd:    2,
			Heading:    "Bab 2 > Keliling Bangun Datar",
			Content:    "Keliling persegi dihitung dengan rumus empat dikali panjang sisi.",
		},
	}

	if err := st.SaveReady(ctx, docID, 2, "FastText=2 hal, Vision=0 hal", "# Bab 1\n...", chunks); err != nil {
		t.Fatalf("SaveReady gagal: %v", err)
	}

	hits, err := st.SearchChunks(ctx, "bagaimana menghitung keliling persegi", 3)
	if err != nil {
		t.Fatalf("SearchChunks gagal: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("SearchChunks mengembalikan 0 hasil")
	}
	if !strings.Contains(hits[0].Content, "Keliling persegi") {
		t.Fatalf("hasil teratas tidak sesuai: %+v", hits[0])
	}
}

func TestFuseRRFAndVectorLiteral(t *testing.T) {
	fts := []ChunkHit{
		{DocumentID: 1, ChunkIndex: 0, Content: "A"},
		{DocumentID: 1, ChunkIndex: 1, Content: "B"},
	}
	vec := []ChunkHit{
		{DocumentID: 1, ChunkIndex: 1, Content: "B"},
		{DocumentID: 1, ChunkIndex: 2, Content: "C"},
	}
	fused := fuseRRF(fts, vec, 3)
	if len(fused) != 3 {
		t.Fatalf("fused len = %d, want 3", len(fused))
	}
	if fused[0].ChunkIndex != 1 {
		t.Fatalf("chunk index 1 (present in both lists) should rank #1, got %d", fused[0].ChunkIndex)
	}

	lit := formatVectorLiteral([]float32{0.5, -0.25})
	if lit != "[0.500000,-0.250000]" {
		t.Fatalf("vector literal = %q, want [0.500000,-0.250000]", lit)
	}
}
