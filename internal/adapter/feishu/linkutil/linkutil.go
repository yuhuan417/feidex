// Package linkutil provides pure markdown link processing and fence-parsing
// functions extracted from the app package.
package linkutil

import (
	"net/url"
	"regexp"
	"strings"

	appattachments "feidex/internal/adapter/feishu/attachments"
)

const (
	FenceMinLen       = 3
	FencePreferredLen = 4
)

var InlineCodeLocalPreviewTargetRe = regexp.MustCompile("`([^`\n]+)`")

func NormalizeCardMarkdown(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	return normalizeIndentedCodeFencesForCard(text)
}

// normalizeIndentedCodeFencesForCard promotes indented fenced code blocks
// (such as fenced blocks nested under ordered/unordered list items) to
// column 0 with blank-line separation. Feishu Card JSON 2.0 markdown silently
// drops fenced code blocks indented inside list items, while top-level fenced
// blocks render reliably. Internal relative indentation inside the code block
// and top-level fenced blocks are preserved verbatim.
func normalizeIndentedCodeFencesForCard(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines)+4)

	inFence := false
	fenceIndented := false
	openIndent := ""
	var openCh byte
	openRun := 0
	needBlankAfterFence := false

	for _, line := range lines {
		if !inFence {
			prefixLen, _ := leadingIndentWidth(line)
			indent := line[:prefixLen]
			trimmed := strings.TrimSpace(line[prefixLen:])
			if ch, run, info, ok := parseFenceLine(trimmed); ok {
				if needBlankAfterFence {
					out = append(out, "")
					needBlankAfterFence = false
				}
				inFence = true
				openCh = ch
				openRun = run
				openIndent = indent
				fenceIndented = indent != ""
				if fenceIndented {
					if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
						out = append(out, "")
					}
					if info != "" {
						out = append(out, strings.Repeat(string(ch), run)+info)
					} else {
						out = append(out, strings.Repeat(string(ch), run))
					}
				} else {
					out = append(out, line)
				}
				continue
			}
			if needBlankAfterFence {
				if strings.TrimSpace(line) != "" {
					out = append(out, "")
				}
				needBlankAfterFence = false
			}
			out = append(out, line)
			continue
		}

		trimmed := strings.TrimSpace(line)
		if ch, run, info, ok := parseFenceLine(trimmed); ok && ch == openCh && run >= openRun && info == "" {
			if fenceIndented {
				out = append(out, strings.Repeat(string(ch), run))
				needBlankAfterFence = true
			} else {
				out = append(out, line)
			}
			inFence = false
			fenceIndented = false
			openIndent = ""
			openCh = 0
			openRun = 0
			continue
		}

		if fenceIndented {
			out = append(out, stripLeadingIndent(line, openIndent))
		} else {
			out = append(out, line)
		}
	}

	return strings.TrimSpace(strings.Join(out, "\n"))
}

func parseFenceLine(trimmed string) (ch byte, run int, info string, ok bool) {
	if trimmed == "" {
		return 0, 0, "", false
	}
	ch = trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, "", false
	}
	for run < len(trimmed) && trimmed[run] == ch {
		run++
	}
	if run < FenceMinLen {
		return 0, 0, "", false
	}
	info = strings.TrimSpace(trimmed[run:])
	// Per CommonMark, backtick fence info strings cannot contain backticks.
	if ch == '`' && strings.ContainsRune(info, '`') {
		return 0, 0, "", false
	}
	return ch, run, info, true
}

func leadingIndentWidth(s string) (prefixLen int, cols int) {
	for prefixLen < len(s) {
		switch s[prefixLen] {
		case ' ':
			cols++
			prefixLen++
		case '\t':
			cols += 4
			prefixLen++
		default:
			return prefixLen, cols
		}
	}
	return prefixLen, cols
}

func stripLeadingIndent(line, openIndent string) string {
	if openIndent == "" || line == "" {
		return line
	}
	if strings.HasPrefix(line, openIndent) {
		return line[len(openIndent):]
	}
	_, targetCols := leadingIndentWidth(openIndent)
	if targetCols <= 0 {
		return line
	}
	i := 0
	cols := 0
	for i < len(line) && cols < targetCols {
		switch line[i] {
		case ' ':
			cols++
			i++
		case '\t':
			cols += 4
			i++
		default:
			return line[i:]
		}
	}
	return line[i:]
}

func LinkifyInlineCodeURLs(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return text
	}
	lines := strings.Split(text, "\n")
	inFence := false
	openFenceLen := 0
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if run, info, ok := ParseBacktickFenceLine(trimmed); ok {
			if !inFence {
				inFence = true
				openFenceLen = run
			} else if info == "" && run >= openFenceLen {
				inFence = false
				openFenceLen = 0
			}
			continue
		}
		if inFence {
			continue
		}
		lines[i] = LinkifyInlineCodeURLsLine(line)
	}
	return strings.Join(lines, "\n")
}

func ParseBacktickFenceLine(trimmed string) (run int, info string, ok bool) {
	trimmed = strings.TrimSpace(trimmed)
	if trimmed == "" || trimmed[0] != '`' {
		return 0, "", false
	}
	run = CountLeadingBackticks(trimmed)
	if run < FenceMinLen {
		return 0, "", false
	}
	info = strings.TrimSpace(trimmed[run:])
	return run, info, true
}

func CountLeadingBackticks(s string) int {
	n := 0
	for n < len(s) && s[n] == '`' {
		n++
	}
	return n
}

func NormalizeLocalFilePreviewTargets(text, workspaceCwd string) string {
	text = strings.TrimSpace(text)
	workspaceCwd = strings.TrimSpace(workspaceCwd)
	if text == "" || workspaceCwd == "" {
		return text
	}
	lines := strings.Split(text, "\n")
	inFence := false
	openFenceLen := 0
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if run, info, ok := ParseBacktickFenceLine(trimmed); ok {
			if !inFence {
				inFence = true
				openFenceLen = run
			} else if info == "" && run >= openFenceLen {
				inFence = false
				openFenceLen = 0
			}
			continue
		}
		if inFence {
			continue
		}
		lines[i] = LinkifyInlineCodeLocalFileRefsLine(line, workspaceCwd)
	}
	return strings.Join(lines, "\n")
}

func LinkifyInlineCodeLocalFileRefsLine(line, workspaceCwd string) string {
	matches := InlineCodeLocalPreviewTargetRe.FindAllStringSubmatchIndex(line, -1)
	if len(matches) == 0 {
		return line
	}
	linkRanges := appattachments.MarkdownLinkFullRe.FindAllStringIndex(line, -1)
	var builder strings.Builder
	last := 0
	changed := false
	for _, match := range matches {
		if len(match) < 4 {
			continue
		}
		start := match[0]
		end := match[1]
		targetStart := match[2]
		targetEnd := match[3]
		builder.WriteString(line[last:start])
		original := line[start:end]
		if RangeWithinAny(start, end, linkRanges) {
			builder.WriteString(original)
			last = end
			continue
		}
		rawTarget := strings.TrimSpace(line[targetStart:targetEnd])
		displayPath, ok := appattachments.LocalLinkDisplayTarget(rawTarget, workspaceCwd)
		if !ok {
			builder.WriteString(original)
			last = end
			continue
		}
		replacement := "[" + EscapeMarkdownLinkLabel(displayPath) + "](" + rawTarget + ")"
		if replacement != original {
			changed = true
		}
		builder.WriteString(replacement)
		last = end
	}
	builder.WriteString(line[last:])
	if !changed {
		return line
	}
	return builder.String()
}

func LinkifyInlineCodeURLsLine(line string) string {
	matches := InlineCodeLocalPreviewTargetRe.FindAllStringSubmatchIndex(line, -1)
	if len(matches) == 0 {
		return line
	}
	linkRanges := appattachments.MarkdownLinkFullRe.FindAllStringIndex(line, -1)
	var builder strings.Builder
	last := 0
	changed := false
	for _, match := range matches {
		if len(match) < 4 {
			continue
		}
		start := match[0]
		end := match[1]
		targetStart := match[2]
		targetEnd := match[3]
		builder.WriteString(line[last:start])
		original := line[start:end]
		if RangeWithinAny(start, end, linkRanges) {
			builder.WriteString(original)
			last = end
			continue
		}
		rawTarget := strings.TrimSpace(line[targetStart:targetEnd])
		urlTarget, ok := InlineCodeURLTarget(rawTarget)
		if !ok {
			builder.WriteString(original)
			last = end
			continue
		}
		replacement := "[" + EscapeMarkdownLinkLabel(urlTarget) + "](" + urlTarget + ")"
		if replacement != original {
			changed = true
		}
		builder.WriteString(replacement)
		last = end
	}
	builder.WriteString(line[last:])
	if !changed {
		return line
	}
	return builder.String()
}

func InlineCodeURLTarget(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	raw = strings.Trim(raw, "\"'")
	if raw == "" {
		return "", false
	}
	if strings.HasPrefix(raw, "<") && strings.HasSuffix(raw, ">") {
		raw = strings.TrimPrefix(strings.TrimSuffix(raw, ">"), "<")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	if !strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https") {
		return "", false
	}
	if strings.TrimSpace(parsed.Host) == "" {
		return "", false
	}
	return raw, true
}

func RangeWithinAny(start, end int, ranges [][]int) bool {
	for _, r := range ranges {
		if len(r) < 2 {
			continue
		}
		if start >= r[0] && end <= r[1] {
			return true
		}
	}
	return false
}

func EscapeMarkdownLinkLabel(value string) string {
	value = strings.TrimSpace(value)
	value = strings.ReplaceAll(value, `[`, `\[`)
	value = strings.ReplaceAll(value, `]`, `\]`)
	return value
}
