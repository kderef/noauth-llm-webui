package tools

import (
	"html"
	"regexp"
	"simple-llm-interface/util"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Turning a web page into text for the model. This is not a full HTML parser: it
// reads tags one by one, which is enough when the result is only text and keeps
// the program free of dependencies.

// Everything inside these is dropped without looking at tags.
var rawElements = map[string]bool{
	"script": true, "style": true, "textarea": true, "iframe": true, "noscript": true, "template": true, "svg": true,
}

// Menus and the like. Forms are kept: some sites wrap the whole page in one.
var skippedElements = map[string]bool{
	"nav": true, "footer": true, "aside": true, "select": true, "button": true, "dialog": true,
}

var blockElements = map[string]bool{
	"address": true, "article": true, "aside": true, "blockquote": true, "body": true, "br": true, "caption": true,
	"dd": true, "details": true, "div": true, "dl": true, "dt": true, "fieldset": true, "figcaption": true,
	"figure": true, "footer": true, "form": true, "header": true, "hr": true, "legend": true, "main": true,
	"nav": true, "ol": true, "option": true, "p": true, "pre": true, "section": true, "summary": true,
	"table": true, "tbody": true, "thead": true, "tr": true, "ul": true,
}

// htmlText returns the title and the readable text of a page.
func htmlText(doc string) (title, text string) {
	title, text, main := scanHTML(doc, true)
	if len(main) >= 500 {
		return title, main
	}
	// An unclosed <nav> or a page built entirely from skipped parts loses its
	// text, so look again with nothing left out.
	if len(text) < 200 {
		if _, all, _ := scanHTML(doc, false); len(all) > 10*len(text) {
			text = all
		}
	}
	return title, text
}

// scanHTML extracts all text, and separately the part inside <main> if there is one.
func scanHTML(doc string, skipMenus bool) (title, text, main string) {
	lower := asciiLower(doc)
	var out strings.Builder
	mainStart, mainEnd := -1, -1
	skipping, depth := "", 0 // element being left out, and how often it is nested
	pre := 0
	newlines := 2   // at the end of out
	spaced := false // out ends with a space

	// lineBreak makes sure at least n line ends come before the next text.
	lineBreak := func(n int) {
		for ; newlines < n; newlines++ {
			out.WriteByte('\n')
		}
	}
	write := func(s string) {
		out.WriteString(s)
		newlines = 0
		spaced = strings.HasSuffix(s, " ")
	}
	emit := func(s string) {
		if skipping != "" || s == "" {
			return
		}
		s = html.UnescapeString(s)
		if pre == 0 {
			s = collapseSpaces(s)
			if newlines > 0 || spaced {
				s = strings.TrimPrefix(s, " ")
			}
		}
		if s != "" {
			write(s)
		}
	}

	for i := 0; i < len(doc); {
		lt := strings.IndexByte(doc[i:], '<')
		if lt < 0 {
			emit(doc[i:])
			break
		}
		emit(doc[i : i+lt])
		i += lt

		if strings.HasPrefix(doc[i:], "<!--") {
			i = after(doc, "-->", i+4)
			continue
		}
		if strings.HasPrefix(doc[i:], "<!") || strings.HasPrefix(doc[i:], "<?") {
			i = after(doc, ">", i)
			continue
		}
		name, closing, end := readTag(lower, i)
		if name == "" {
			emit("<") // a plain "less than"
			i++
			continue
		}
		selfClosed := strings.HasSuffix(lower[i:end], "/>")
		i = end

		if !closing && name == "title" {
			stop := indexFrom(lower, "</title", i)
			if title == "" {
				title = strings.TrimSpace(collapseSpaces(html.UnescapeString(doc[i:stop])))
				title = util.TruncateRunes(title, 200)
			}
			i = after(lower, ">", stop)
			continue
		}
		if rawElements[name] {
			if !closing && !(selfClosed && name == "svg") {
				i = after(lower, ">", indexFrom(lower, "</"+name, i))
			}
			continue
		}

		if skipping != "" {
			if name == skipping {
				if closing {
					depth--
				} else {
					depth++
				}
				if depth == 0 {
					skipping = ""
				}
			}
			continue
		}
		if skipMenus && !closing && skippedElements[name] {
			lineBreak(1)
			skipping, depth = name, 1
			continue
		}

		switch {
		case len(name) == 2 && name[0] == 'h' && name[1] >= '1' && name[1] <= '6':
			lineBreak(2)
			if !closing {
				write(strings.Repeat("#", int(name[1]-'0')) + " ")
			}
		case name == "li":
			lineBreak(1)
			if !closing {
				write("- ")
			}
		case name == "td" || name == "th":
			if closing {
				write(" | ")
			}
		case name == "p" || name == "table" || name == "pre":
			lineBreak(2)
		case blockElements[name]:
			lineBreak(1)
		}
		if name == "pre" {
			if closing {
				pre = max(pre-1, 0)
			} else {
				pre++
			}
		}
		if name == "main" {
			if !closing && mainStart < 0 {
				mainStart = out.Len()
			} else if closing && mainStart >= 0 {
				mainEnd = out.Len()
			}
		}
	}

	if mainEnd >= 0 {
		main = tidyLines(out.String()[mainStart:mainEnd])
	}
	return title, tidyLines(out.String()), main
}

// readTag reads the tag starting at lower[i] == '<' and returns the position after
// it. name is "" when this is not a tag. A ">" inside quotes doesn't end it.
func readTag(lower string, i int) (name string, closing bool, end int) {
	i++
	if i < len(lower) && lower[i] == '/' {
		closing = true
		i++
	}
	start := i
	for i < len(lower) && (lower[i] >= 'a' && lower[i] <= 'z' || i > start && (lower[i] >= '0' && lower[i] <= '9' || lower[i] == '-' || lower[i] == ':')) {
		i++
	}
	name = lower[start:i]
	if name == "" {
		return "", false, i
	}
	var quote byte
	for ; i < len(lower); i++ {
		c := lower[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '>':
			return name, closing, i + 1
		case (c == '"' || c == '\'') && lower[i-1] == '=': // elsewhere it is a stray quote
			quote = c
		}
	}
	return name, closing, len(lower)
}

// indexFrom finds sub at or after from, or returns the end of s.
func indexFrom(s, sub string, from int) int {
	if n := strings.Index(s[from:], sub); n >= 0 {
		return from + n
	}
	return len(s)
}

// after returns the position behind the next sub.
func after(s, sub string, from int) int {
	return min(indexFrom(s, sub, from)+len(sub), len(s))
}

// asciiLower keeps every byte position, which strings.ToLower doesn't.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// collapseSpaces turns each run of white space into one space and drops
// invisible characters.
func collapseSpaces(s string) string {
	var sb strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = true
			continue
		case r == '\u00ad' || r == '\u200b' || r == '\ufeff':
			continue
		}
		if space {
			sb.WriteByte(' ')
			space = false
		}
		sb.WriteRune(r)
	}
	if space {
		sb.WriteByte(' ')
	}
	return sb.String()
}

// tidyLines drops empty list items and table rows and repeated blank lines.
func tidyLines(s string) string {
	var out []string
	blank := true
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimRight(line, " \t\r")
		if line != "" && strings.Trim(line, " \t|-#") == "" {
			continue
		}
		if line == "" {
			if !blank {
				out = append(out, "")
			}
			blank = true
			continue
		}
		out = append(out, line)
		blank = false
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

var charsetPattern = regexp.MustCompile(`(?i)<meta[^>]+charset\s*=\s*["']?([\w-]+)`)

func metaCharset(body []byte) string {
	if m := charsetPattern.FindSubmatch(body[:min(len(body), 4096)]); m != nil {
		return string(m[1])
	}
	return ""
}

// decodeText converts a page to UTF-8. Besides UTF-8 it knows the Western European
// encoding still found on older sites; ok is false for anything else.
func decodeText(body []byte, charset string) (text string, ok bool) {
	if utf8.Valid(body) {
		return string(body), true
	}
	switch strings.ToLower(charset) {
	case "utf-8", "utf8": // a few broken bytes, or cut off inside a character
		return strings.ToValidUTF8(string(body), "\ufffd"), true
	case "", "iso-8859-1", "iso-8859-15", "latin1", "windows-1252", "us-ascii":
		var sb strings.Builder
		for _, b := range body {
			if b >= 0x80 && b < 0xa0 {
				sb.WriteRune(windows1252[b-0x80])
			} else {
				sb.WriteRune(rune(b))
			}
		}
		return sb.String(), true
	}
	return "", false
}

// Characters 0x80 to 0x9f; the rest of windows-1252 equals Unicode.
var windows1252 = [32]rune{
	'€', 0xfffd, '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', 0xfffd, 'Ž', 0xfffd,
	0xfffd, '‘', '’', '“', '”', '•', '–', '—', '˜', '™', 'š', '›', 'œ', 0xfffd, 'ž', 'Ÿ',
}
