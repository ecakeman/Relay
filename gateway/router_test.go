package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The standard library router is the independent compatibility reference. The
// marker also checks that routing does not rewrite the request seen by handlers.
func TestHTTPRouterMatchesServeMux(t *testing.T) {
	var routes []httpRoute
	for _, endpoint := range []struct{ method, path string }{
		{http.MethodGet, "/healthz"},
		{http.MethodGet, "/readyz"},
		{http.MethodGet, "/v1/models"},
		{http.MethodPost, "/v1/chat/completions"},
		{http.MethodPost, "/v1/responses"},
		{http.MethodPost, "/v1/messages"},
		{http.MethodPost, "/v1/messages/count_tokens"},
	} {
		marker := endpoint.method + " " + endpoint.path
		routes = append(routes, httpRoute{method: endpoint.method, path: endpoint.path, handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("X-Matched-Route", marker)
			fmt.Fprintf(w, "%s\nmethod=%s path=%s raw_path=%s query=%s\n", marker, r.Method, r.URL.Path, r.URL.RawPath, r.URL.RawQuery)
		}})
	}
	reference := http.NewServeMux()
	for _, route := range routes {
		reference.HandleFunc(route.method+" "+route.path, route.handler)
	}
	actual := newHTTPRouter(routes)

	type requestCase struct{ method, target string }
	var cases []requestCase
	for _, route := range routes {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodOptions, http.MethodConnect} {
			cases = append(cases, requestCase{method, route.path})
		}
	}
	for _, target := range []string{
		"/", "/missing", "/HEALTHZ", "/healthz/", "/v1/messages/", "/v1/messages/count_tokens/",
		"//healthz?keep=a%2Fb&space=x+y", "/v1//models?keep=1", "/v1/./models?keep=1", "/v1/../healthz?keep=1",
		"/%68ealthz", "/v1/%6dodels?keep=a%2Fb", "/v1%2Fmodels", "/v1%2fmodels", "/v1/%2Fmodels",
		"/%2e/healthz", "/%2E/healthz", "/v1/%2e%2e/healthz", "/v1/%252e%252e/healthz",
		"/v1//%2Fmodels?keep=a%2Fb", "/v1/%2e/../models?keep=a%2Fb", "/%2f/../healthz?keep=a%2Fb",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodOptions, http.MethodConnect} {
			cases = append(cases, requestCase{method, target})
		}
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			request := func() *http.Request {
				// Construct a path-form request before changing the method so CONNECT
				// does not turn the test target into an authority-form URL.
				r := httptest.NewRequest(http.MethodGet, "http://relay"+tc.target, nil)
				r.Method = tc.method
				return r
			}
			want, got := httptest.NewRecorder(), httptest.NewRecorder()
			reference.ServeHTTP(want, request())
			actual.ServeHTTP(got, request())
			if got.Code != want.Code || got.Body.String() != want.Body.String() {
				t.Errorf("response = %d %q, want %d %q", got.Code, got.Body.String(), want.Code, want.Body.String())
			}
			for _, header := range []string{"Allow", "Location", "Content-Type", "X-Content-Type-Options", "X-Matched-Route"} {
				if got.Header().Get(header) != want.Header().Get(header) {
					t.Errorf("%s = %q, want %q", header, got.Header().Get(header), want.Header().Get(header))
				}
			}
		})
	}
}

func TestHTTPRouterHEADOverHTTP(t *testing.T) {
	for _, tc := range []struct {
		path   string
		status int
		body   string
	}{
		{path: "/healthz", status: http.StatusOK, body: "{\"status\":\"ok\"}\n"},
		{path: "/catalog", status: http.StatusUnauthorized, body: "{\"error\":{\"type\":\"invalid_api_key\"}}\n"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			methods := make(chan string, 2)
			server := httptest.NewServer(newHTTPRouter([]httpRoute{{
				method: http.MethodGet,
				path:   tc.path,
				handler: func(w http.ResponseWriter, r *http.Request) {
					methods <- r.Method
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Cache-Control", "no-store")
					w.Header().Set("X-Response-Source", "route-handler")
					if tc.status == http.StatusUnauthorized {
						w.Header().Set("WWW-Authenticate", "Bearer")
					}
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				},
			}}))
			defer server.Close()
			client := server.Client()
			client.Timeout = 3 * time.Second
			var getHeaders http.Header
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				r, err := http.NewRequest(method, server.URL+tc.path, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := client.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil || resp.StatusCode != tc.status {
					t.Fatalf("%s: status=%d body read error=%v, want status=%d", method, resp.StatusCode, err, tc.status)
				}
				select {
				case seen := <-methods:
					if seen != method {
						t.Fatalf("handler received %s, want %s", seen, method)
					}
				default:
					t.Fatalf("%s did not reach the GET handler", method)
				}
				if method == http.MethodGet {
					if string(body) != tc.body {
						t.Fatalf("GET body=%q, want %q", body, tc.body)
					}
					getHeaders = resp.Header
					continue
				}
				if len(body) != 0 {
					t.Fatalf("HEAD body=%q, want empty body", body)
				}
				for _, header := range []string{"Content-Type", "Content-Length", "Cache-Control", "WWW-Authenticate", "X-Response-Source"} {
					if resp.Header.Get(header) != getHeaders.Get(header) {
						t.Errorf("HEAD %s=%q, GET %s=%q", header, resp.Header.Get(header), header, getHeaders.Get(header))
					}
				}
			}
		})
	}
}

type routerUnreadBody struct{ reads int }

func (b *routerUnreadBody) Read([]byte) (int, error) { b.reads++; return 0, io.EOF }
func (*routerUnreadBody) Close() error               { return nil }

func TestGatewayRejectsBeforeReadingBody(t *testing.T) {
	for _, loaded := range []bool{false, true} {
		for _, auth := range []struct{ name, authorization, apiKey string }{
			{name: "missing"},
			{name: "malformed", authorization: "Basic caller", apiKey: "relay-key"},
			{name: "conflicting", authorization: "Bearer relay-key", apiKey: "other-key"},
		} {
			for _, endpoint := range []struct{ method, path string }{
				{http.MethodGet, "/v1/models"},
				{http.MethodPost, "/v1/chat/completions"},
				{http.MethodPost, "/v1/responses"},
				{http.MethodPost, "/v1/messages"},
				{http.MethodPost, "/v1/messages/count_tokens"},
			} {
				t.Run(fmt.Sprintf("loaded=%t/%s/%s", loaded, auth.name, endpoint.path), func(t *testing.T) {
					g := &gateway{}
					if loaded {
						g.view.Store(&catalog{keys: map[string]apiKey{digest("relay-key"): {ID: "key", MemberID: "member"}}})
					}
					r := httptest.NewRequest(endpoint.method, endpoint.path, nil)
					body := &routerUnreadBody{}
					r.Body = body
					r.Header.Set("Authorization", auth.authorization)
					r.Header.Set("X-Api-Key", auth.apiKey)
					r.Header.Set("X-Relay-Request-Id", "caller-supplied")
					w := httptest.NewRecorder()
					g.handler().ServeHTTP(w, r)
					code, kind := http.StatusServiceUnavailable, "not_ready"
					if loaded {
						code, kind = http.StatusUnauthorized, "invalid_api_key"
					}
					if w.Code != code || body.reads != 0 {
						t.Fatalf("status=%d body reads=%d, want status=%d and no reads", w.Code, body.reads, code)
					}
					id := w.Header().Get("X-Relay-Request-Id")
					if id == "" || id == "caller-supplied" || w.Header().Get("Content-Type") != "application/json" {
						t.Fatal("invalid response headers", w.Header())
					}
					want := map[string]any{"error": map[string]any{"type": kind, "message": strings.ReplaceAll(kind, "_", " ")}}
					if strings.HasPrefix(endpoint.path, "/v1/messages") {
						want["type"] = "error"
					}
					var got map[string]any
					if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || !reflect.DeepEqual(got, want) {
						t.Fatalf("body=%s, want %#v (decode error: %v)", w.Body.Bytes(), want, err)
					}
				})
			}
		}
	}
}

func TestGatewayHealthAndModelsDoNotRequireRuntimeDependencies(t *testing.T) {
	g := &gateway{}
	health := httptest.NewRecorder()
	g.handler().ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if health.Code != http.StatusOK || health.Body.String() != "{\"status\":\"ok\"}\n" || health.Header().Get("X-Relay-Request-Id") != "" {
		t.Fatalf("health status=%d headers=%v body=%s", health.Code, health.Header(), health.Body.String())
	}
	g.view.Store(&catalog{
		keys:      map[string]apiKey{digest("relay-key"): {ID: "key", MemberID: "member"}},
		published: []string{"alpha"},
	})
	for _, header := range []string{"Authorization", "X-Api-Key"} {
		t.Run(header, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
			value := "relay-key"
			if header == "Authorization" {
				value = "Bearer " + value
			}
			r.Header.Set(header, value)
			w := httptest.NewRecorder()
			g.handler().ServeHTTP(w, r)
			if w.Code != http.StatusOK || w.Header().Get("X-Relay-Request-Id") == "" || w.Body.String() != "{\"data\":[{\"created\":0,\"id\":\"alpha\",\"object\":\"model\",\"owned_by\":\"relay\"}],\"object\":\"list\"}\n" {
				t.Fatalf("models status=%d headers=%v body=%s", w.Code, w.Header(), w.Body.String())
			}
		})
	}
}
