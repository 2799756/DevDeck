package main

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const truncateMarker = "\n…（已省略中间内容）…\n"

var (
	redactURLCreds     = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s@]+)@`)
	redactCookieHdr    = regexp.MustCompile(`(?i)(\b(?:set-)?cookie\s*:\s*).+$`)
	redactAuthHdr      = regexp.MustCompile(`(?i)(\b(?:proxy-)?authorization\s*[:=]\s*)(?:(bearer|basic|token|digest)\s+)?("[^"\r\n]*"|'[^'\r\n]*'|[^\s,;'"` + "`" + `}\]\r\n][^,;'"` + "`" + `}\]\r\n]*)`)
	redactBearerTok    = regexp.MustCompile(`(?i)(\bbearer\s+)([^\s,;'"` + "`" + `]+)`)
	redactSecretPref   = regexp.MustCompile(`\b(?:sk-[a-zA-Z0-9_-]{8,}|gh[pousr]_[a-zA-Z0-9_]{8,}|github_pat_[a-zA-Z0-9_]{8,}|AKIA[0-9A-Z]{16}|eyJ[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{6,})\b`)
	redactKVSecret     = regexp.MustCompile(`(?i)(["']?[a-z0-9_.-]*(?:(?:proxy-)?authorization|password|passwd|pwd|secret|api[_-]?key|access[_-]?token|refresh[_-]?token|auth[_-]?token|client[_-]?secret|private[_-]?key|x-api-key|x-auth-token|token|cookie|credential)[a-z0-9_.-]*["']?\s*[:=]\s*)("[^"\r\n]*"|'[^'\r\n]*'|(?:(?:bearer|basic|token|digest)\s+)?\[已脱敏\]|(?:[^\s,&;}\]]|\[已脱敏\])+)`)
	redactCLIFlag      = regexp.MustCompile(`(?i)(--?(?:password|passwd|secret|api[_-]?key|token)\s+)("[^"\r\n]*"|'[^'\r\n]*'|[^\s]+)`)
	remoteAbsolutePath = regexp.MustCompile(`(?i)(?:[a-z]:[\\/]|\\\\|/[^/\s])[^"'\r\n]*`)
)

func redactMatchedValue(prefix, val string) string {
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		return prefix + val[:1] + "[已脱敏]" + val[len(val)-1:]
	}
	return prefix + "[已脱敏]"
}

// redactExcerpt masks common credentials and blocks private key blocks.
// Aligned with usage.go redactExcerpt.
func redactExcerpt(raw string) string {
	if strings.Contains(strings.ToUpper(raw), "PRIVATE KEY") {
		return "（含私钥标记，已隐藏全部内容）"
	}
	if !strings.ContainsAny(raw, ":=\r\n") && !redactBearerTok.MatchString(raw) && !redactSecretPref.MatchString(raw) && !redactCLIFlag.MatchString(raw) {
		return strings.TrimSpace(raw)
	}
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"), "\n")
	for i, line := range lines {
		line = redactURLCreds.ReplaceAllString(line, "${1}[已脱敏]@")
		line = redactCookieHdr.ReplaceAllString(line, "${1}[已脱敏]")
		line = redactAuthHdr.ReplaceAllStringFunc(line, func(m string) string {
			sub := redactAuthHdr.FindStringSubmatch(m)
			if len(sub) < 4 {
				return m
			}
			prefix := sub[1]
			if sub[2] != "" {
				prefix += sub[2] + " "
			}
			return redactMatchedValue(prefix, strings.TrimSpace(sub[3]))
		})
		line = redactBearerTok.ReplaceAllString(line, "${1}[已脱敏]")
		line = redactSecretPref.ReplaceAllString(line, "[已脱敏]")
		line = redactKVSecret.ReplaceAllStringFunc(line, func(m string) string {
			sub := redactKVSecret.FindStringSubmatch(m)
			if len(sub) < 3 {
				return m
			}
			val := sub[2]
			if val == "[已脱敏]" || strings.EqualFold(val, "bearer [已脱敏]") || strings.EqualFold(val, "basic [已脱敏]") || strings.EqualFold(val, "token [已脱敏]") || strings.EqualFold(val, "digest [已脱敏]") {
				return m
			}
			return redactMatchedValue(sub[1], val)
		})
		line = redactCLIFlag.ReplaceAllStringFunc(line, func(m string) string {
			sub := redactCLIFlag.FindStringSubmatch(m)
			if len(sub) < 3 {
				return m
			}
			return redactMatchedValue(sub[1], sub[2])
		})
		lines[i] = line
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// remoteText redacts secrets before masking absolute paths, matching remote_sessions.go.
func remoteText(s string) string {
	return remoteAbsolutePath.ReplaceAllString(redactExcerpt(s), "[路径]")
}

func remoteTime(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).Format("01-02 15:04")
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	s = s[:maxBytes]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func truncateHeadTailBytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= len(truncateMarker)+16 {
		return truncateUTF8Bytes(s, maxBytes)
	}
	avail := maxBytes - len(truncateMarker)
	headLimit := avail / 2
	tailLimit := avail - headLimit
	head := truncateUTF8Bytes(s, headLimit)
	tail := s[len(s)-tailLimit:]
	for len(tail) > 0 && !utf8.ValidString(tail) {
		tail = tail[1:]
	}
	return head + truncateMarker + tail
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i] + "…"
		}
		count++
	}
	return s
}

func validRequestID(id string) bool {
	if len(id) == 0 || len(id) > 128 || id == "." || id == ".." {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == ':'
		if !ok {
			return false
		}
	}
	return true
}

func sessionTitleFromPrompt(text string) string {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 {
		return "未命名任务"
	}
	return truncateRunes(strings.Join(fields, " "), 80)
}
