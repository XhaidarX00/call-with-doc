package botapi

import (
	"strings"
	"testing"
)

func TestSplitAndFormatHTML(t *testing.T) {
	in := "**Judul**\nNilai `1/2 < 3/4` dan *catatan*\n```go\nx := a & b\n```"
	out := SplitAndFormatHTML(in, 3800)
	if len(out) != 1 {
		t.Fatalf("len = %d, want 1", len(out))
	}
	res := out[0]
	if !strings.Contains(res, "<b>Judul</b>") ||
		!strings.Contains(res, "<code>1/2 &lt; 3/4</code>") ||
		!strings.Contains(res, "<i>catatan</i>") ||
		!strings.Contains(res, `<pre><code class="language-go">x := a &amp; b</code></pre>`) {
		t.Fatalf("hasil HTML tidak sesuai:\n%s", res)
	}
}

func TestSplitAndFormatHTMLLaTeXFallback(t *testing.T) {
	in := `Contoh Tambahan Penjumlahan dan Perkalian

1. Penjumlahan Ribuan
$$\begin{array}{r}
2.340 \\
1.425 \\
\hline
3.765
\end{array}$$

2. Perkalian Puluhan
$$\begin{matrix}
35 \\
12 \\
\hline
70 \\
35 \\
\hline
420
\end{matrix}$$

Rumus inline: $35 \times 12 = 420$, pecahan $\frac{1}{2} + \sqrt{9}$, dan \(a^2 \leq b^2\).
Harga $100 dan $200 tidak boleh berubah.`

	out := SplitAndFormatHTML(in, 3800)
	if len(out) != 1 {
		t.Fatalf("len = %d, want 1", len(out))
	}
	res := out[0]

	if strings.Contains(res, `\begin{`) || strings.Contains(res, `\end{`) || strings.Contains(res, `\hline`) || strings.Contains(res, `$$`) {
		t.Fatalf("sintaks LaTeX mentah masih tersisa:\n%s", res)
	}
	if !strings.Contains(res, "<pre>2.340\n1.425\n-------\n3.765</pre>") {
		t.Fatalf("array penjumlahan tidak terformat ke <pre>:\n%s", res)
	}
	if !strings.Contains(res, "<pre>35\n12\n-------\n70\n35\n-------\n420</pre>") {
		t.Fatalf("matrix perkalian tidak terformat ke <pre>:\n%s", res)
	}
	if !strings.Contains(res, "<code>35 × 12 = 420</code>") ||
		!strings.Contains(res, "<code>1/2 + √(9)</code>") ||
		!strings.Contains(res, "<code>a² ≤ b²</code>") {
		t.Fatalf("inline LaTeX tidak terkonversi rapi:\n%s", res)
	}
	if !strings.Contains(res, "Harga $100 dan $200 tidak boleh berubah.") {
		t.Fatalf("teks mata uang ikut berubah:\n%s", res)
	}
}
