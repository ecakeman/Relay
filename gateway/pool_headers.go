package main

import (
	"bytes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
)

var errPoolHeaders = errors.New("invalid or protected pool headers")

// A missing encryption field identifies a snapshot written before header classification.
func (p *pool) UnmarshalJSON(data []byte) error {
	type plainPool pool
	wire := struct {
		*plainPool
		Public    json.RawMessage `json:"headers"`
		Encrypted json.RawMessage `json:"secret_headers_enc"`
	}{plainPool: (*plainPool)(p)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return errPoolHeaders
	}
	if len(wire.Public) != 0 && !bytes.Equal(wire.Public, []byte("null")) {
		headers, err := decodeHeaders(wire.Public)
		if err != nil {
			return err
		}
		p.Headers = headers
	}
	p.legacyHeaders = len(wire.Encrypted) == 0 && len(p.Headers) != 0
	if len(wire.Encrypted) != 0 && json.Unmarshal(wire.Encrypted, &p.SecretHeadersEnc) != nil {
		return errPoolHeaders
	}
	return nil
}

func decodeHeaders(raw []byte) (map[string]string, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, errPoolHeaders
	}
	result := map[string]string{}
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		name, ok := token.(string)
		var value *string
		lower := strings.ToLower(name)
		if err != nil || !ok || seen[lower] || len(result) >= 32 || d.Decode(&value) != nil || value == nil || !safeFixedHeader(name, *value) {
			return nil, errPoolHeaders
		}
		seen[lower] = true
		result[name] = *value
	}
	if _, err := d.Token(); err != nil || len(bytes.TrimSpace(raw[d.InputOffset():])) != 0 {
		return nil, errPoolHeaders
	}
	return result, nil
}

func sensitiveHeaderName(name string) bool {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') })
	compact := strings.Join(words, "")
	for _, word := range []string{"auth", "secret", "token", "password", "passwd", "credential", "apikey", "accesskey", "privatekey", "signingkey", "signature", "sessionkey"} {
		if strings.Contains(compact, word) {
			return true
		}
	}
	return strings.HasSuffix(compact, "key") || slices.Contains(words, "key") || slices.Contains(words, "pwd") || slices.Contains(words, "session")
}

func (p *pool) openHeaders(aead cipher.AEAD) error {
	if p.legacyHeaders {
		return errors.New("legacy pool headers require a migrated snapshot")
	}
	public := make(map[string]bool, len(p.Headers))
	for name, value := range p.Headers {
		key := strings.ToLower(name)
		if !safeFixedHeader(name, value) || public[key] || sensitiveHeaderName(name) {
			return errPoolHeaders
		}
		public[key] = true
	}
	if len(public) > 32 {
		return errPoolHeaders
	}
	if p.SecretHeadersEnc == "" {
		return nil
	}
	ciphertext, err := base64.StdEncoding.DecodeString(p.SecretHeadersEnc)
	n := aead.NonceSize()
	if err != nil || len(ciphertext) < n+aead.Overhead() {
		return errPoolHeaders
	}
	clear, err := aead.Open(nil, ciphertext[:n], ciphertext[n:], []byte("relay/pool-headers/v1:"+p.ID))
	if err != nil {
		return errPoolHeaders
	}
	p.secretHeaders, err = decodeHeaders(clear)
	if err != nil || len(public)+len(p.secretHeaders) > 32 {
		return errPoolHeaders
	}
	for name := range p.secretHeaders {
		if public[strings.ToLower(name)] {
			return errPoolHeaders
		}
	}
	return nil
}

// Preserve response bindings across migration or resealing of identical header values.
func (p *pool) scopeHeaders() map[string]string {
	if len(p.secretHeaders) == 0 {
		return p.Headers
	}
	headers := make(map[string]string, len(p.Headers)+len(p.secretHeaders))
	maps.Copy(headers, p.Headers)
	maps.Copy(headers, p.secretHeaders)
	return headers
}

func (p *pool) sealLegacyHeaders(aead cipher.AEAD) error {
	clear, err := json.Marshal(p.Headers)
	if err != nil {
		return errPoolHeaders
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	p.SecretHeadersEnc = base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, clear, []byte("relay/pool-headers/v1:"+p.ID)))
	p.Headers = map[string]string{}
	p.legacyHeaders = false
	return nil
}
