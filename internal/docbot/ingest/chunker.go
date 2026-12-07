package ingest

import (
	"regexp"
	"strconv"
	"strings"

	"doc-bot-web/internal/docbot/store"
)

var pageMarkerRe = regexp.MustCompile(`^<!--\s*PAGE\s+(\d+)\s*-->$`)

// PageMarkdown represents finalized Markdown for a single page.
type PageMarkdown struct {
	PageNumber int
	Markdown   string
}

// ParsePageMarkedMarkdown splits clean Markdown containing <!-- PAGE N --> markers into per-page entries.
func ParsePageMarkedMarkdown(md string, fallbackPages []TriagedPage) []PageMarkdown {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var out []PageMarkdown
	currentPage := 0
	if len(fallbackPages) > 0 {
		currentPage = fallbackPages[0].PageNumber
	}
	var buf strings.Builder

	flush := func() {
		txt := strings.TrimSpace(buf.String())
		if txt != "" && currentPage > 0 {
			out = append(out, PageMarkdown{
				PageNumber: currentPage,
				Markdown:   txt,
			})
		}
		buf.Reset()
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if m := pageMarkerRe.FindStringSubmatch(trimmed); len(m) == 2 {
			flush()
			if p, err := strconv.Atoi(m[1]); err == nil && p > 0 {
				currentPage = p
			}
			continue
		}
		buf.WriteString(line)
		buf.WriteByte('\n')
	}
	flush()

	// Fallback if LLM omitted markers
	if len(out) == 0 && strings.TrimSpace(md) != "" && len(fallbackPages) > 0 {
		out = append(out, PageMarkdown{
			PageNumber: fallbackPages[0].PageNumber,
			Markdown:   strings.TrimSpace(md),
		})
	}
	return out
}

// ChunkPages builds heading-aware ~350-word chunks while preserving page ranges.
func ChunkPages(pages []PageMarkdown, targetWords int) []store.ChunkInput {
	if targetWords <= 0 {
		targetWords = 350
	}

	type block struct {
		page    int
		heading string
		text    string
		words   int
	}

	var blocks []block
	h1, h2, h3 := "", "", ""

	currentHeading := func() string {
		var parts []string
		if h1 != "" {
			parts = append(parts, h1)
		}
		if h2 != "" {
			parts = append(parts, h2)
		}
		if h3 != "" {
			parts = append(parts, h3)
		}
		return strings.Join(parts, " > ")
	}

	for _, p := range pages {
		paras := splitMarkdownBlocks(p.Markdown)
		for _, para := range paras {
			trimmed := strings.TrimSpace(para)
			if trimmed == "" {
				continue
			}
			if strings.HasPrefix(trimmed, "# ") {
				h1 = strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
				h2, h3 = "", ""
			} else if strings.HasPrefix(trimmed, "## ") {
				h2 = strings.TrimSpace(strings.TrimPrefix(trimmed, "## "))
				h3 = ""
			} else if strings.HasPrefix(trimmed, "### ") {
				h3 = strings.TrimSpace(strings.TrimPrefix(trimmed, "### "))
			}

			blocks = append(blocks, block{
				page:    p.PageNumber,
				heading: currentHeading(),
				text:    trimmed,
				words:   len(strings.Fields(trimmed)),
			})
		}
	}

	var chunks []store.ChunkInput
	var curText strings.Builder
	curWords := 0
	curHeading := ""
	pageStart := 0
	pageEnd := 0
	idx := 0

	flushChunk := func() {
		txt := strings.TrimSpace(curText.String())
		if txt == "" {
			return
		}
		chunks = append(chunks, store.ChunkInput{
			ChunkIndex: idx,
			PageStart:  pageStart,
			PageEnd:    pageEnd,
			Heading:    curHeading,
			Content:    txt,
		})
		idx++
		curText.Reset()
		curWords = 0
		pageStart = 0
		pageEnd = 0
	}

	for _, b := range blocks {
		headingChanged := curWords > 120 && b.heading != "" && b.heading != curHeading
		if curWords > 0 && (curWords+b.words > targetWords || headingChanged) {
			flushChunk()
		}
		if curWords == 0 {
			curHeading = b.heading
			pageStart = b.page
			pageEnd = b.page
		}
		if b.page < pageStart || pageStart == 0 {
			pageStart = b.page
		}
		if b.page > pageEnd {
			pageEnd = b.page
		}
		if curText.Len() > 0 {
			curText.WriteString("\n\n")
		}
		curText.WriteString(b.text)
		curWords += b.words
	}
	flushChunk()

	return chunks
}

func splitMarkdownBlocks(md string) []string {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var blocks []string
	var buf strings.Builder
	inCode := false
	inTable := false

	flush := func() {
		if buf.Len() > 0 {
			blocks = append(blocks, strings.TrimSpace(buf.String()))
			buf.Reset()
		}
	}

	for _, line := range lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") {
			inCode = !inCode
			buf.WriteString(line)
			buf.WriteByte('\n')
			continue
		}
		if inCode {
			buf.WriteString(line)
			buf.WriteByte('\n')
			continue
		}
		isTableLine := strings.HasPrefix(t, "|")
		if isTableLine {
			if !inTable && buf.Len() > 0 {
				flush()
			}
			inTable = true
			buf.WriteString(line)
			buf.WriteByte('\n')
			continue
		}
		if inTable {
			flush()
			inTable = false
		}
		if t == "" {
			flush()
			continue
		}
		if strings.HasPrefix(t, "#") && buf.Len() > 0 {
			flush()
		}
		buf.WriteString(line)
		buf.WriteByte('\n')
	}
	flush()
	return blocks
}
