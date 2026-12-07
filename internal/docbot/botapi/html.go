package botapi

import (
	"html"
	"regexp"
	"strings"
)

var (
	reAllowedHTMLTag = regexp.MustCompile(`(?is)</?(?:b|strong|i|em|u|ins|s|strike|del|blockquote(?:\s+expandable)?|tg-spoiler|a(?:\s+href="[^"]+")?|span(?:\s+class="tg-spoiler")?|br\s*/?)>`)
	reMDHeading      = regexp.MustCompile(`(?m)^#{1,6}\s+(.+)$`)
	reMDBullet       = regexp.MustCompile(`(?m)^[ \t]*[-*]\s+`)
	reMDLink         = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^\s)]+)\)`)
	reMDBoldStar     = regexp.MustCompile(`\*\*([^\n*](?:[^\n]*?[^\n*])?)\*\*`)
	reMDBoldUnder    = regexp.MustCompile(`(^|[^\w])__([^\n_](?:[^\n]*?[^\n_])?)__([^\w]|$)`)
	reMDStrike       = regexp.MustCompile(`~~([^\n~]+)~~`)
	reMDItalicStar   = regexp.MustCompile(`(^|[^\w*])\*([^\s*](?:[^\n*]*?[^\s*])?)\*([^\w*]|$)`)
	reMDItalicUnder  = regexp.MustCompile(`(^|[^\w])_([^\s_](?:[^\n_]*?[^\s_])?)_([^\w]|$)`)
	reLatexBeginEnv  = regexp.MustCompile(`\\begin\{[a-zA-Z*]+\}(?:\{[^}]*\})*`)
	reLatexEndEnv    = regexp.MustCompile(`\\end\{[a-zA-Z*]+\}`)
	reLatexRowBreak  = regexp.MustCompile(`[ \t]*\\\\(?:\[[^\]]*\])?[ \t]*\n?`)
	reLatexCline     = regexp.MustCompile(`\\cline\{[^}]*\}`)
	reLatexFrac      = regexp.MustCompile(`\\d?frac\{([^{}]+)\}\{([^{}]+)\}`)
	reLatexSqrt      = regexp.MustCompile(`\\sqrt\{([^{}]+)\}`)
	reLatexTextWrap  = regexp.MustCompile(`\\(?:text|mathrm|mathbf|mathit|operatorname)\{([^{}]+)\}`)
	latexReplacer    = strings.NewReplacer(
		`\hline`, "-------",
		`\times`, "×",
		`\cdot`, "·",
		`\div`, "÷",
		`\pm`, "±",
		`\mp`, "∓",
		`\leq`, "≤",
		`\le`, "≤",
		`\geq`, "≥",
		`\ge`, "≥",
		`\neq`, "≠",
		`\ne`, "≠",
		`\approx`, "≈",
		`\equiv`, "≡",
		`\infty`, "∞",
		`\Rightarrow`, "⇒",
		`\Leftrightarrow`, "⇔",
		`\rightarrow`, "→",
		`\leftarrow`, "←",
		`\to`, "→",
		`^\circ`, "°",
		`\degree`, "°",
		`\pi`, "π",
		`\alpha`, "α",
		`\beta`, "β",
		`\theta`, "θ",
		`\left`, "",
		`\right`, "",
		`\,`, " ",
		`\;`, " ",
		`\:`, " ",
		`\!`, "",
		`\%`, "%",
		`^{2}`, "²",
		`^2`, "²",
		`^{3}`, "³",
		`^3`, "³",
	)
)

// SplitAndFormatHTML splits long messages and normalizes HTML/Markdown into valid Telegram Bot API HTML.
func SplitAndFormatHTML(input string, maxRunes int) []string {
	if maxRunes <= 0 {
		maxRunes = 3800
	}
	parts := splitRunesOnNewline(strings.TrimSpace(strings.ReplaceAll(input, "\r\n", "\n")), maxRunes)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if strings.TrimSpace(p) == "" {
			continue
		}
		out = append(out, normalizeToTelegramHTML(p))
	}
	return out
}

func normalizeToTelegramHTML(input string) string {
	type segment struct {
		isCode bool
		html   string
	}

	var segs []segment
	i := 0
	n := len(input)
	var prose strings.Builder

	flushProse := func() {
		if prose.Len() > 0 {
			segs = append(segs, segment{isCode: false, html: prose.String()})
			prose.Reset()
		}
	}

	for i < n {
		if hasPrefixFold(input[i:], "<pre") {
			if endRel := indexFold(input[i:], "</pre>"); endRel >= 0 {
				flushProse()
				end := i + endRel + len("</pre>")
				segs = append(segs, segment{isCode: true, html: input[i:end]})
				i = end
				continue
			}
		}
		if hasPrefixFold(input[i:], "<code>") {
			if endRel := indexFold(input[i:], "</code>"); endRel >= 0 {
				flushProse()
				end := i + endRel + len("</code>")
				segs = append(segs, segment{isCode: true, html: input[i:end]})
				i = end
				continue
			}
		}
		if strings.HasPrefix(input[i:], "```") {
			if closeRel := strings.Index(input[i+3:], "```"); closeRel >= 0 {
				flushProse()
				inner := input[i+3 : i+3+closeRel]
				lang := ""
				if nl := strings.IndexByte(inner, '\n'); nl >= 0 {
					lang = strings.TrimSpace(inner[:nl])
					inner = inner[nl+1:]
				}
				inner = strings.TrimSuffix(inner, "\n")
				escaped := html.EscapeString(inner)
				if lang != "" && isSafeLangIdent(lang) {
					segs = append(segs, segment{isCode: true, html: `<pre><code class="language-` + lang + `">` + escaped + `</code></pre>`})
				} else {
					segs = append(segs, segment{isCode: true, html: `<pre>` + escaped + `</pre>`})
				}
				i = i + 3 + closeRel + 3
				continue
			}
		}
		if input[i] == '`' {
			if closeRel := strings.IndexByte(input[i+1:], '`'); closeRel >= 0 {
				candidate := input[i+1 : i+1+closeRel]
				if !strings.ContainsRune(candidate, '\n') && candidate != "" {
					flushProse()
					segs = append(segs, segment{isCode: true, html: "<code>" + html.EscapeString(candidate) + "</code>"})
					i = i + 1 + closeRel + 1
					continue
				}
			}
		}
		if strings.HasPrefix(input[i:], "$$") {
			if closeRel := strings.Index(input[i+2:], "$$"); closeRel >= 0 {
				flushProse()
				segs = append(segs, segment{isCode: true, html: renderLatexToHTML(input[i+2:i+2+closeRel], true)})
				i = i + 2 + closeRel + 2
				continue
			}
		}
		if strings.HasPrefix(input[i:], `\[`) {
			if closeRel := strings.Index(input[i+2:], `\]`); closeRel >= 0 {
				flushProse()
				segs = append(segs, segment{isCode: true, html: renderLatexToHTML(input[i+2:i+2+closeRel], true)})
				i = i + 2 + closeRel + 2
				continue
			}
		}
		if strings.HasPrefix(input[i:], `\(`) {
			if closeRel := strings.Index(input[i+2:], `\)`); closeRel >= 0 {
				flushProse()
				segs = append(segs, segment{isCode: true, html: renderLatexToHTML(input[i+2:i+2+closeRel], false)})
				i = i + 2 + closeRel + 2
				continue
			}
		}
		if input[i] == '$' && (i+1 >= n || input[i+1] != '$') {
			if closeRel := strings.IndexByte(input[i+1:], '$'); closeRel >= 0 {
				candidate := input[i+1 : i+1+closeRel]
				if looksLikeInlineLatex(candidate) {
					flushProse()
					segs = append(segs, segment{isCode: true, html: renderLatexToHTML(candidate, false)})
					i = i + 1 + closeRel + 1
					continue
				}
			}
		}
		prose.WriteByte(input[i])
		i++
	}
	flushProse()

	var out strings.Builder
	for _, seg := range segs {
		if seg.isCode {
			out.WriteString(seg.html)
		} else {
			out.WriteString(transformProse(seg.html))
		}
	}
	return out.String()
}

func transformProse(s string) string {
	var protected []string
	tokenPrefix := "\x00TGH"
	tokenSuffix := "\x00"

	masked := reAllowedHTMLTag.ReplaceAllStringFunc(s, func(tag string) string {
		if strings.HasPrefix(strings.ToLower(tag), "<br") {
			return "\n"
		}
		idx := len(protected)
		protected = append(protected, tag)
		return tokenPrefix + itoa(idx) + tokenSuffix
	})

	masked = convertMarkdownBlockquotes(masked)
	masked = strings.ReplaceAll(masked, "&", "&amp;")
	masked = reAllowedHTMLTag.ReplaceAllStringFunc(masked, func(tag string) string {
		idx := len(protected)
		protected = append(protected, tag)
		return tokenPrefix + itoa(idx) + tokenSuffix
	})
	masked = strings.ReplaceAll(masked, "<", "&lt;")
	masked = strings.ReplaceAll(masked, ">", "&gt;")

	masked = reMDHeading.ReplaceAllString(masked, "<b>$1</b>")
	masked = reMDBullet.ReplaceAllString(masked, "• ")
	masked = reMDLink.ReplaceAllString(masked, `<a href="$2">$1</a>`)
	masked = reMDBoldStar.ReplaceAllString(masked, "<b>$1</b>")
	masked = reMDBoldUnder.ReplaceAllString(masked, "${1}<b>${2}</b>${3}")
	masked = reMDStrike.ReplaceAllString(masked, "<s>$1</s>")
	masked = reMDItalicStar.ReplaceAllString(masked, "${1}<i>${2}</i>${3}")
	masked = reMDItalicUnder.ReplaceAllString(masked, "${1}<i>${2}</i>${3}")

	for idx, tag := range protected {
		masked = strings.ReplaceAll(masked, tokenPrefix+itoa(idx)+tokenSuffix, tag)
	}
	return masked
}

func convertMarkdownBlockquotes(s string) string {
	lines := strings.Split(s, "\n")
	var out []string
	var quoteBuf []string

	flushQuote := func() {
		if len(quoteBuf) == 0 {
			return
		}
		out = append(out, "<blockquote>"+strings.Join(quoteBuf, "\n")+"</blockquote>")
		quoteBuf = nil
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, ">") {
			q := strings.TrimPrefix(trimmed, ">")
			q = strings.TrimPrefix(q, " ")
			quoteBuf = append(quoteBuf, q)
		} else {
			flushQuote()
			out = append(out, line)
		}
	}
	flushQuote()
	return strings.Join(out, "\n")
}

func splitRunesOnNewline(s string, maxRunes int) []string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return []string{s}
	}
	var out []string
	for len(runes) > 0 {
		n := maxRunes
		if n > len(runes) {
			n = len(runes)
		}
		if n < len(runes) {
			for i := n; i > n/2; i-- {
				if runes[i-1] == '\n' {
					n = i
					break
				}
			}
		}
		out = append(out, strings.TrimSpace(string(runes[:n])))
		runes = runes[n:]
	}
	return out
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func indexFold(s, substr string) int {
	return strings.Index(strings.ToLower(s), strings.ToLower(substr))
}

func isSafeLangIdent(lang string) bool {
	for _, r := range lang {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '+') {
			return false
		}
	}
	return true
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// looksLikeInlineLatex guards against treating currency amounts like "$100 ... $200" as math.
func looksLikeInlineLatex(s string) bool {
	if s == "" || strings.ContainsRune(s, '\n') {
		return false
	}
	if s[0] == ' ' || s[len(s)-1] == ' ' {
		return false
	}
	if strings.ContainsAny(s, `\^_=+*/<>{}`) {
		return true
	}
	runes := []rune(s)
	return len(runes) <= 3 && ((runes[0] >= 'a' && runes[0] <= 'z') || (runes[0] >= 'A' && runes[0] <= 'Z'))
}

// renderLatexToHTML converts unsupported LaTeX math/array blocks into Telegram-safe <pre> or <code> HTML.
func renderLatexToHTML(raw string, display bool) string {
	isMultiLine := strings.Contains(raw, `\\`) || strings.Contains(raw, `\hline`) || reLatexBeginEnv.MatchString(raw)

	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = reLatexBeginEnv.ReplaceAllString(s, "")
	s = reLatexEndEnv.ReplaceAllString(s, "")
	s = reLatexCline.ReplaceAllString(s, "-------")
	s = reLatexRowBreak.ReplaceAllString(s, "\n")

	for i := 0; i < 3; i++ {
		next := reLatexFrac.ReplaceAllString(s, "$1/$2")
		next = reLatexSqrt.ReplaceAllString(next, "√($1)")
		next = reLatexTextWrap.ReplaceAllString(next, "$1")
		if next == s {
			break
		}
		s = next
	}

	s = latexReplacer.Replace(s)
	s = strings.ReplaceAll(s, "&", "  ")

	lines := strings.Split(s, "\n")
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmedRight := strings.TrimRight(line, " \t")
		if len(cleaned) == 0 && strings.TrimSpace(trimmedRight) == "" {
			continue
		}
		cleaned = append(cleaned, strings.TrimLeft(trimmedRight, "\t"))
	}
	for len(cleaned) > 0 && strings.TrimSpace(cleaned[len(cleaned)-1]) == "" {
		cleaned = cleaned[:len(cleaned)-1]
	}

	out := strings.Join(cleaned, "\n")
	if out == "" {
		out = strings.TrimSpace(raw)
	}
	if display && (isMultiLine || strings.ContainsRune(out, '\n')) {
		return "<pre>" + html.EscapeString(out) + "</pre>"
	}
	return "<code>" + html.EscapeString(out) + "</code>"
}
