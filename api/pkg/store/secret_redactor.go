package store

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"
)

const (
	ephemeralSecretTTL            = 2 * time.Hour
	maxEphemeralSecretsPerSession = 64
	maxEphemeralSecretsTotal      = 2048
	maxJSONRedactDepth            = 4
)

type ephemeralSecretEntry struct {
	sessionID string
	expiresAt time.Time
	// substrings are replaced directly in string values and text payloads (len >= 4).
	substrings []string
	// shortValues are short (<4 byte) trimmed secrets scrubbed in JSON value
	// positions (e.g. inside a "values" object or JSON key-value text) so they
	// don't corrupt ordinary prose.
	shortValues []string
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
			entry.shortValues = append(entry.shortValues, s)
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

	if len(entry.substrings) == 0 && len(entry.shortValues) == 0 {
		return
	}

	ephemeralSecretsMu.Lock()
	defer ephemeralSecretsMu.Unlock()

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
	if perSession >= maxEphemeralSecretsPerSession {
		for i, e := range kept {
			if e.sessionID == sessionID {
				kept = append(kept[:i], kept[i+1:]...)
				break
			}
		}
	}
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

func collectActiveEphemeralSecrets(sessionIDs []string) ([]string, []string) {
	now := time.Now()
	ephemeralSecretsMu.RLock()
	defer ephemeralSecretsMu.RUnlock()
	if len(ephemeralSecrets) == 0 {
		return nil, nil
	}
	filterBySession := false
	for _, id := range sessionIDs {
		if id != "" {
			filterBySession = true
			break
		}
	}
	var subs []string
	var shorts []string
	for _, e := range ephemeralSecrets {
		if !e.expiresAt.After(now) {
			continue
		}
		if filterBySession && e.sessionID != "" {
			matched := false
			for _, id := range sessionIDs {
				if id != "" && e.sessionID == id {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		subs = append(subs, e.substrings...)
		shorts = append(shorts, e.shortValues...)
	}
	return subs, shorts
}

func redactTextWithSecrets(content string, subs, shorts []string) string {
	for _, tok := range subs {
		content = strings.ReplaceAll(content, tok, "<redacted>")
	}
	for _, v := range shorts {
		content = strings.ReplaceAll(content, `:"`+v+`"`, `:"<redacted>"`)
		content = strings.ReplaceAll(content, `: "`+v+`"`, `: "<redacted>"`)
		content = strings.ReplaceAll(content, `:\"`+v+`\"`, `:\"<redacted>\"`)
		content = strings.ReplaceAll(content, `: \"`+v+`\"`, `: \"<redacted>\"`)
	}
	return content
}

func marshalJSONNoEscapeHTML(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func decodeJSONWithNumbers(raw []byte) (any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, false
	}
	// Require EOF so mixed text ("{...}\ntrailing prose") or JSONL streams fall
	// back to full-string redaction instead of silently truncating trailing data.
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return root, true
}

func redactJSONNode(node any, subs, shorts []string, inValuesMap bool, depth int) (any, bool) {
	switch val := node.(type) {
	case map[string]any:
		changed := false
		for k, v := range val {
			childInValues := inValuesMap || k == "values"
			next, c := redactJSONNode(v, subs, shorts, childInValues, depth)
			if c {
				val[k] = next
				changed = true
			}
		}
		return val, changed
	case []any:
		changed := false
		for i, item := range val {
			next, c := redactJSONNode(item, subs, shorts, inValuesMap, depth)
			if c {
				val[i] = next
				changed = true
			}
		}
		return val, changed
	case string:
		orig := val
		// Recurse into JSON-encoded strings (e.g. MCP tool_result text inside
		// LLM request bodies) so double/triple-escaped characters (&, <, >, ", \)
		// are decoded, scrubbed, and re-encoded as valid JSON.
		if depth < maxJSONRedactDepth {
			if nested, ok := decodeJSONWithNumbers([]byte(val)); ok {
				if redactedNested, c := redactJSONNode(nested, subs, shorts, inValuesMap, depth+1); c {
					if encoded, err := marshalJSONNoEscapeHTML(redactedNested); err == nil {
						val = string(encoded)
					}
				}
			}
		}
		if inValuesMap {
			trimmed := strings.TrimSpace(val)
			for _, sv := range shorts {
				if val == sv || trimmed == sv {
					val = "<redacted>"
					break
				}
			}
		}
		val = redactTextWithSecrets(val, subs, shorts)
		return val, val != orig
	default:
		// Numbers (json.Number), booleans, and nulls are never altered so
		// numeric JSON fields like {"max_tokens": 48210} remain valid JSONB.
		return node, false
	}
}

// RedactEphemeralSecrets scrubs active ephemeral secrets for sessionID from content.
func RedactEphemeralSecrets(sessionID, content string) string {
	return RedactEphemeralSecretsForSessions(content, sessionID)
}

// RedactEphemeralSecretsForSessions scrubs active ephemeral secrets belonging to
// any of sessionIDs (e.g. both a child thread session and its parent sandbox
// session). When all sessionIDs are empty, all active entries are applied.
func RedactEphemeralSecretsForSessions(content string, sessionIDs ...string) string {
	if content == "" {
		return content
	}
	subs, shorts := collectActiveEphemeralSecrets(sessionIDs)
	if len(subs) == 0 && len(shorts) == 0 {
		return content
	}
	if root, ok := decodeJSONWithNumbers([]byte(content)); ok {
		if redacted, changed := redactJSONNode(root, subs, shorts, false, 0); changed {
			if encoded, err := marshalJSONNoEscapeHTML(redacted); err == nil {
				return string(encoded)
			}
		}
	}
	return redactTextWithSecrets(content, subs, shorts)
}

// RedactEphemeralSecretsBytes scrubs active ephemeral secrets from a JSON or
// text payload byte slice using JSON-aware string traversal so nested/double-
// escaped tool results are scrubbed without ever breaking numeric JSONB fields.
// Returns the original slice with zero allocations when no secrets are active.
func RedactEphemeralSecretsBytes(sessionID string, payload []byte) []byte {
	if len(payload) == 0 {
		return payload
	}
	subs, shorts := collectActiveEphemeralSecrets([]string{sessionID})
	if len(subs) == 0 && len(shorts) == 0 {
		return payload
	}
	if root, ok := decodeJSONWithNumbers(payload); ok {
		redacted, changed := redactJSONNode(root, subs, shorts, false, 0)
		if !changed {
			return payload
		}
		if encoded, err := marshalJSONNoEscapeHTML(redacted); err == nil {
			return encoded
		}
	}
	redacted := redactTextWithSecrets(string(payload), subs, shorts)
	if len(redacted) == len(payload) && redacted == string(payload) {
		return payload
	}
	return []byte(redacted)
}
