package store

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

const (
	ephemeralSecretTTL            = 2 * time.Hour
	maxEphemeralSecretsPerSession = 64
	maxEphemeralSecretsTotal      = 2048
)

type ephemeralSecretEntry struct {
	sessionID string
	expiresAt time.Time
	// substrings are replaced directly everywhere in text/JSON payloads (len >= 4).
	substrings []string
	// jsonValues are short (<4 byte) secrets scrubbed only in JSON value shapes
	// so short values (e.g. "ab" or "42") don't corrupt ordinary prose.
	jsonValues []string
}

var (
	ephemeralSecretsMu sync.RWMutex
	ephemeralSecrets   []ephemeralSecretEntry
)

// RegisterEphemeralSecret records a secret value delivered to a session so
// subsequent chat transcripts and LLM proxy call logs scrub raw, trimmed, and
// JSON-escaped encodings of it until TTL expiry. Bounded in memory and count.
func RegisterEphemeralSecret(sessionID, value string) {
	if value == "" {
		return
	}
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return
	}
	now := time.Now()
	entry := ephemeralSecretEntry{
		sessionID: sessionID,
		expiresAt: now.Add(ephemeralSecretTTL),
	}

	seen := make(map[string]struct{}, 8)
	addVariant := func(s string) {
		if s == "" {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		if len(trimmed) >= 4 {
			entry.substrings = append(entry.substrings, s)
		} else {
			entry.jsonValues = append(entry.jsonValues, s)
		}
	}

	for _, base := range []string{value, trimmed} {
		addVariant(base)
		// Standard json.Marshal escapes &, <, >, ", \, and control chars.
		if htmlEscaped, err := json.Marshal(base); err == nil && len(htmlEscaped) >= 2 {
			addVariant(string(htmlEscaped[1 : len(htmlEscaped)-1]))
		}
		// Encoder with EscapeHTML(false) matches serde_json / JSON.stringify.
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(base); err == nil {
			s := strings.TrimRight(buf.String(), "\n")
			if len(s) >= 2 {
				addVariant(s[1 : len(s)-1])
			}
		}
	}

	if len(entry.substrings) == 0 && len(entry.jsonValues) == 0 {
		return
	}

	ephemeralSecretsMu.Lock()
	defer ephemeralSecretsMu.Unlock()

	// Evict expired entries first.
	kept := ephemeralSecrets[:0]
	perSession := 0
	for _, e := range ephemeralSecrets {
		if !e.expiresAt.After(now) {
			continue
		}
		kept = append(kept, e)
		if e.sessionID == sessionID {
			perSession++
		}
	}
	// Enforce per-session cap by dropping oldest entry for this session.
	if perSession >= maxEphemeralSecretsPerSession {
		for i, e := range kept {
			if e.sessionID == sessionID {
				kept = append(kept[:i], kept[i+1:]...)
				break
			}
		}
	}
	// Enforce global cap by dropping oldest overall.
	if len(kept) >= maxEphemeralSecretsTotal {
		kept = kept[len(kept)-maxEphemeralSecretsTotal+1:]
	}
	ephemeralSecrets = append(kept, entry)
}

// ClearEphemeralSecretsForTesting clears the in-process ephemeral secret ring.
func ClearEphemeralSecretsForTesting() {
	ephemeralSecretsMu.Lock()
	defer ephemeralSecretsMu.Unlock()
	ephemeralSecrets = nil
}

// RedactEphemeralSecrets scrubs active ephemeral secrets from content.
// When sessionID is non-empty, only entries for that session (or global entries)
// are applied; when sessionID is empty, all active entries are applied.
func RedactEphemeralSecrets(sessionID, content string) string {
	if content == "" {
		return content
	}
	now := time.Now()
	ephemeralSecretsMu.RLock()
	if len(ephemeralSecrets) == 0 {
		ephemeralSecretsMu.RUnlock()
		return content
	}
	var subs []string
	var jvals []string
	for _, e := range ephemeralSecrets {
		if !e.expiresAt.After(now) {
			continue
		}
		if sessionID != "" && e.sessionID != "" && e.sessionID != sessionID {
			continue
		}
		subs = append(subs, e.substrings...)
		jvals = append(jvals, e.jsonValues...)
	}
	ephemeralSecretsMu.RUnlock()

	for _, tok := range subs {
		content = strings.ReplaceAll(content, tok, "<redacted>")
	}
	for _, v := range jvals {
		content = strings.ReplaceAll(content, `:"`+v+`"`, `:"<redacted>"`)
		content = strings.ReplaceAll(content, `: "`+v+`"`, `: "<redacted>"`)
		content = strings.ReplaceAll(content, `:\"`+v+`\"`, `:\"<redacted>\"`)
	}
	return content
}

// RedactEphemeralSecretsBytes scrubs active ephemeral secrets from a raw payload
// byte slice, returning the original slice unchanged with zero allocations when
// no secrets are active.
func RedactEphemeralSecretsBytes(sessionID string, payload []byte) []byte {
	if len(payload) == 0 {
		return payload
	}
	ephemeralSecretsMu.RLock()
	empty := len(ephemeralSecrets) == 0
	ephemeralSecretsMu.RUnlock()
	if empty {
		return payload
	}
	redacted := RedactEphemeralSecrets(sessionID, string(payload))
	if len(redacted) == len(payload) && redacted == string(payload) {
		return payload
	}
	return []byte(redacted)
}
