package main

import (
	"errors"
	"regexp"
	"strings"
)

const projectVaultNotice = "Память не принимает пароли, закрытые ключи и токены. Сохраните их в локальном хранилище проекта на Mac («Секреты проекта»)."

var errMemoryCredential = errors.New(projectVaultNotice)

var credentialPatterns = []*regexp.Regexp{
	// Shell, dotenv, JSON, YAML and Markdown assignments.
	regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])(?:[a-z0-9]+[-_])*?(?:passwords?|passwd|passphrases?|pwd|tokens?|secrets?|api[-_ ]?key|private[-_ ]?key|access[-_ ]?key|credentials)(?:[-_](?:token|key|value|password))?["']*[\p{Zs}\t]*[:=][\p{Zs}\t\r\n]*\S`),
	regexp.MustCompile(`(?i)--(?:password|passwd|passphrase|token|secret|api-key|private-key|access-key)(?:=|[\p{Zs}\t]+)\S`),
	// A password pasted inline from instructions or a note.
	regexp.MustCompile(`(?i)(?:^|[^\pL\pN_])(?:парол(?:ь|я|ем|ю|и|ей|ями|ям|ях)|секрет(?:а)?|токен(?: доступа)?|(?:закрытый|приватный) ключ|ключ доступа|код доступа)(?:[\p{Zs}\t]+(?:от|для)[\p{Zs}\t]+[^=:—\r\n]{1,120})?["']*[\p{Zs}\t]*(?::|=|—)[\p{Zs}\t\r\n]*\S`),
	// Credential lists in Markdown may use a heading without a colon.
	regexp.MustCompile(`(?im)^[\t #*-]*(?:(?:список[\t ]+)?парол(?:и|ей)|(?:list of[\t ]+)?passwords)(?:[\t ]+[^\r\n]{1,120})?[\t ]*\r?\n(?:[\t ]*\r?\n)*[\t ]*(?:[-*][\t ]+|\|)`),
	regexp.MustCompile(`(?i)\bauthorization["']*[\p{Zs}\t]*[:=][\p{Zs}\t]*["']?(?:bearer|basic)[\p{Zs}\t]+[^\s"']+`),
	regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s/:@]+:[^\s/@]+@`),
	// WireGuard keys are base64 encodings of 32 bytes, including bare values.
	regexp.MustCompile(`(?:^|[^A-Za-z0-9+/=])[A-Za-z0-9+/]{42}[AEIMQUYcgkosw048]=(?:[^A-Za-z0-9+/=]|$)`),
	regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[baprs]-[A-Za-z0-9-]{10,}|sk-(?:proj-|ant-|live-|test-)?[A-Za-z0-9_-]{20,}|AKIA[A-Z0-9]{16})\b`),
}

func containsMemoryCredential(text string) bool {
	// Ignore inline Markdown backticks. Credentials may be split by a
	// fenced block or a line break after their label.
	text = strings.NewReplacer("`", "", "**", "").Replace(text)
	if keyHeader.MatchString(text) {
		return true
	}
	for _, pattern := range credentialPatterns {
		if pattern.MatchString(text) {
			return true
		}
	}
	return false
}

// Memory writes use a fixed error with no user-controlled text. This runs
// before authorisation, the journal and the wire, as well as at the wire
// boundary for local callers that do not use JSON-RPC.
func checkMemoryWrite(name string, args map[string]any) error {
	switch name {
	case "memory_remember", "memory_session_end", "note", "memory_session_start":
	default:
		return nil
	}
	var text strings.Builder
	for _, key := range []string{"text", "summary", "hint", "file", "symbol", "source", "area", "path", "client"} {
		if value, ok := args[key].(string); ok {
			text.WriteString(value)
			text.WriteByte('\n')
		}
	}
	switch observations := args["observations"].(type) {
	case []string:
		for _, value := range observations {
			text.WriteString(value)
			text.WriteByte('\n')
		}
	case []any:
		for _, item := range observations {
			if value, ok := item.(string); ok {
				text.WriteString(value)
				text.WriteByte('\n')
			}
		}
	}
	if containsMemoryCredential(text.String()) {
		return errMemoryCredential
	}
	return nil
}
