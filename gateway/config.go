package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

type member struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
}

type apiKey struct {
	ID       string `json:"id"`
	MemberID string `json:"member_id"`
	Hash     string `json:"key_hash"`
	Enabled  bool   `json:"enabled"`
}

type pool struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	BaseURL          string            `json:"base_url"`
	Headers          map[string]string `json:"headers"`
	Enabled          bool              `json:"enabled"`
	SecretHeadersEnc string            `json:"secret_headers_enc"`
	secretHeaders    map[string]string
	legacyHeaders    bool
}

type account struct {
	ID        string `json:"id"`
	PoolID    string `json:"pool_id"`
	OwnerID   string `json:"owner_id"`
	Name      string `json:"name"`
	SecretEnc string `json:"secret_enc"`
	Limit     int    `json:"max_concurrency"`
	Enabled   bool   `json:"enabled"`
}

type model struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

type mapping struct {
	ID           string   `json:"id"`
	PoolID       string   `json:"pool_id"`
	ModelID      string   `json:"model_id"`
	Upstream     string   `json:"upstream_model"`
	Protocol     string   `json:"protocol"`
	Capabilities []string `json:"capabilities"`
	Enabled      bool     `json:"enabled"`
}

type snapshot struct {
	Schema    int       `json:"schema_version"`
	EventID   string    `json:"event_id"`
	Version   int64     `json:"version"`
	Kind      string    `json:"kind"`
	CreatedAt time.Time `json:"created_at"`
	Members   []member  `json:"members"`
	Keys      []apiKey  `json:"keys"`
	Pools     []pool    `json:"pools"`
	Accounts  []account `json:"accounts"`
	Models    []model   `json:"models"`
	Mappings  []mapping `json:"mappings"`
}

type route struct {
	pool    pool
	account account
	model   model
	mapping mapping
	secret  string
	scope   string
}

type catalog struct {
	version   int64
	keys      map[string]apiKey
	models    map[string]model
	published []string
	routes    map[[2]string][]route
	accounts  []account
}

func newAEAD(encoded string) (cipher.AEAD, error) {
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(key) != 32 {
		return nil, errors.New("RELAY_MASTER_KEY must be 32 base64-encoded bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (s snapshot) compile(aead cipher.AEAD) (*catalog, error) {
	if s.Schema != 1 || s.Version < 1 || s.Kind != "snapshot" || s.EventID == "" {
		return nil, errors.New("invalid snapshot envelope")
	}
	c := &catalog{version: s.Version, keys: map[string]apiKey{}, models: map[string]model{}, routes: map[[2]string][]route{}, accounts: s.Accounts}
	members := map[string]member{}
	pools := map[string]pool{}
	models := map[string]model{}
	for _, m := range s.Members {
		if _, ok := members[m.ID]; ok || m.ID == "" {
			return nil, errors.New("invalid member identity")
		}
		members[m.ID] = m
	}
	for _, k := range s.Keys {
		m, ok := members[k.MemberID]
		h, err := hex.DecodeString(k.Hash)
		if !ok || k.ID == "" || err != nil || len(h) != sha256.Size {
			return nil, errors.New("invalid key metadata")
		}
		if k.Enabled && m.Enabled {
			if _, exists := c.keys[k.Hash]; exists {
				return nil, errors.New("duplicate key digest")
			}
			c.keys[k.Hash] = k
		}
	}
	for _, p := range s.Pools {
		u, err := url.Parse(p.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, errors.New("invalid pool URL")
		}
		if _, ok := pools[p.ID]; ok || p.ID == "" {
			return nil, errors.New("invalid pool identity")
		}
		if err := p.openHeaders(aead); err != nil {
			return nil, err
		}
		pools[p.ID] = p
	}
	for _, m := range s.Models {
		if _, ok := models[m.ID]; ok || m.ID == "" || m.Name == "" {
			return nil, errors.New("invalid model identity")
		}
		models[m.ID] = m
		if m.Enabled {
			if _, exists := c.models[m.Name]; exists {
				return nil, errors.New("duplicate model name")
			}
			c.models[m.Name] = m
		}
	}
	accounts := map[string][]route{}
	accountIDs := map[string]bool{}
	for _, a := range s.Accounts {
		p, ok := pools[a.PoolID]
		_, owner := members[a.OwnerID]
		if !ok || !owner || a.ID == "" || a.Limit < 1 || accountIDs[a.ID] {
			return nil, errors.New("invalid account metadata")
		}
		accountIDs[a.ID] = true
		if !p.Enabled || !a.Enabled {
			continue
		}
		packed, err := base64.StdEncoding.DecodeString(a.SecretEnc)
		if err != nil || len(packed) < aead.NonceSize()+aead.Overhead() {
			return nil, errors.New("invalid encrypted credential")
		}
		plain, err := aead.Open(nil, packed[:aead.NonceSize()], packed[aead.NonceSize():], nil)
		if err != nil || len(plain) == 0 || strings.ContainsAny(string(plain), "\r\n") {
			return nil, errors.New("credential decryption failed")
		}
		accounts[p.ID] = append(accounts[p.ID], route{pool: p, account: a, secret: string(plain)})
	}
	published := map[string]bool{}
	for _, m := range s.Mappings {
		model, ok := models[m.ModelID]
		p, exists := pools[m.PoolID]
		if !ok || !exists || m.Upstream == "" || !slices.Contains([]string{"chat", "responses", "messages"}, m.Protocol) {
			return nil, errors.New("invalid model mapping")
		}
		if !m.Enabled || !model.Enabled || !p.Enabled {
			continue
		}
		if !published[model.Name] {
			published[model.Name] = true
			c.published = append(c.published, model.Name)
		}
		key := [2]string{model.Name, m.Protocol}
		for _, r := range accounts[m.PoolID] {
			r.mapping = m
			r.model = model
			// A response reference may only travel back to the same upstream
			// namespace, even after an administrator edits a pool or mapping.
			identity, err := json.Marshal([]any{r.account.ID, r.pool.ID, r.pool.BaseURL, r.pool.scopeHeaders(), digest(r.secret), model.ID, m.Protocol, m.Upstream})
			if err != nil {
				return nil, err
			}
			r.scope = digest(string(identity))
			c.routes[key] = append(c.routes[key], r)
		}
	}
	slices.Sort(c.published)
	return c, nil
}

func protectedHeader(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "proxy-authorization", "proxy-authenticate", "x-api-key", "api-key", "cookie", "set-cookie", "host", "connection", "proxy-connection", "keep-alive", "te", "trailer", "transfer-encoding", "content-length", "content-type", "content-encoding", "upgrade", "forwarded", "via", "accept-encoding", "user-agent", "idempotency-key", "x-idempotency-key":
		return true
	}
	return strings.HasPrefix(strings.ToLower(name), "x-forwarded-") || strings.HasPrefix(strings.ToLower(name), "x-relay-")
}

func safeFixedHeader(name, value string) bool {
	if name == "" || len(name) > 128 || len(value) > 2048 || protectedHeader(name) {
		return false
	}
	const tokenChars = "!#$%&'*+-.^_`|~0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	for _, r := range name {
		if !strings.ContainsRune(tokenChars, r) {
			return false
		}
	}
	for _, r := range value {
		if r < 32 || r > 126 {
			return false
		}
	}
	return true
}

func digest(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }

func (c *catalog) authenticate(h http.Header) (apiKey, bool) {
	raw := h.Get("X-Api-Key")
	if auth := h.Get("Authorization"); auth != "" {
		scheme, bearer, ok := strings.Cut(auth, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || (raw != "" && raw != bearer) {
			return apiKey{}, false
		}
		raw = bearer
	}
	if raw == "" || strings.ContainsAny(raw, " \r\n\t") {
		return apiKey{}, false
	}
	key, ok := c.keys[digest(raw)]
	return key, ok
}
