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
