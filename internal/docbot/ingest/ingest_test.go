package ingest

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseVisionJSONAndLatexRepair(t *testing.T) {
	raw := "```json\n" + `{"pages":[{"page_number":1,"detected_type":"textbook","markdown":"Rumus: $\alpha + \frac{1}{2} + \sqrt{x}$ dan $\theta$"}]}` + "\n```"
	resp, err := parseVisionJSON(raw)
	if err != nil {
		t.Fatalf("parseVisionJSON gagal: %v", err)
	}
	if len(resp.Pages) != 1 {
		t.Fatalf("jumlah halaman = %d, ingin 1", len(resp.Pages))
	}
	fixed := repairLatexControlChars(resp.Pages[0].Markdown)
	want := `Rumus: $\alpha + \frac{1}{2} + \sqrt{x}$ dan $\theta$`
	if fixed != want {
		t.Fatalf("hasil repair:\n got: %q\nwant: %q", fixed, want)
	}
}

func TestChunkPagesPreservesHeadingsAndPages(t *testing.T) {
	md := `<!-- PAGE 1 -->
# Bab 1 Pecahan

Pecahan sederhana adalah bagian dari keseluruhan.

<!-- PAGE 2 -->
## 1.1 Pecahan Senilai

Contohnya $\frac{1}{2} = \frac{2}{4}$.`
	pages := ParsePageMarkedMarkdown(md, []TriagedPage{{PageNumber: 1}, {PageNumber: 2}})
	if len(pages) != 2 {
		t.Fatalf("ParsePageMarkedMarkdown = %d halaman, ingin 2", len(pages))
	}
	chunks := ChunkPages(pages, 12)
	if len(chunks) < 2 {
		t.Fatalf("ChunkPages = %d chunk, ingin >= 2", len(chunks))
	}
	if chunks[0].PageStart != 1 {
		t.Fatalf("chunk[0].PageStart = %d, ingin 1", chunks[0].PageStart)
	}
	last := chunks[len(chunks)-1]
	if last.PageEnd != 2 || last.Heading != "Bab 1 Pecahan > 1.1 Pecahan Senilai" {
		t.Fatalf("chunk terakhir tidak sesuai: pageEnd=%d heading=%q", last.PageEnd, last.Heading)
	}
}

func TestTriageSampleMathPDF(t *testing.T) {
	pdfPath := filepath.Join("..", "..", "..", "pdf-materi-matematika-kelas-3-semester-1_compress.pdf")
	data, err := os.ReadFile(pdfPath)
	if err != nil {
		t.Skipf("file test PDF tidak ditemukan: %v", err)
	}
	pages, err := TriagePDF(data, 100)
	if err != nil {
		t.Fatalf("TriagePDF gagal: %v", err)
	}
	if len(pages) == 0 {
		t.Fatal("TriagePDF mengembalikan 0 halaman")
	}
	fastCount, visionCount := 0, 0
	for _, p := range pages {
		switch p.Route {
		case RouteFastText:
			fastCount++
		case RouteVision:
			visionCount++
			if len(p.ImageBytes) == 0 {
				t.Fatalf("halaman vision %d memiliki ImageBytes kosong", p.PageNumber)
			}
		}
	}
	t.Logf("TriagePDF sukses: total=%d halaman (FastText=%d, Vision=%d)", len(pages), fastCount, visionCount)
}
