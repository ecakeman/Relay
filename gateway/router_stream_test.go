package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// These writers deliberately expose only their declared optional interfaces.
// Embedding ResponseRecorder would hide an adapter that assumes every writer
// implements http.Flusher or discards a lower-level FlushError.
type routerPlainWriter struct {
	header      http.Header
	status      int
	headerCalls int
	body        bytes.Buffer
}

func (w *routerPlainWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *routerPlainWriter) WriteHeader(status int) {
	w.headerCalls++
	if w.status == 0 {
		w.status = status
	}
}

func (w *routerPlainWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.body.Write(data)
}

type routerErrorFlushWriter struct {
	routerPlainWriter
	flushes int
	err     error
}

func (w *routerErrorFlushWriter) FlushError() error {
	w.flushes++
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.err
}

type routerLegacyFlushWriter struct {
	routerPlainWriter
	flushes int
}

func (w *routerLegacyFlushWriter) Flush() {
	w.flushes++
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
}

type routerDualFlushWriter struct {
	*routerErrorFlushWriter
	legacyFlushes int
}

func (w *routerDualFlushWriter) Flush() { w.legacyFlushes++ }

func TestHTTPRouterPreservesFlushErrors(t *testing.T) {
	for _, kind := range []string{"FlushError only", "both flush interfaces"} {
		t.Run(kind, func(t *testing.T) {
			failure := errors.New("downstream flush failed")
			writer := &routerErrorFlushWriter{err: failure}
			dual := &routerDualFlushWriter{routerErrorFlushWriter: writer}
			var underlying http.ResponseWriter = writer
			if kind == "both flush interfaces" {
				underlying = dual
			}
			var observed error
			handler := newHTTPRouter([]httpRoute{{
				method: http.MethodGet,
				path:   "/stream",
				handler: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusAccepted)
					observed = http.NewResponseController(w).Flush()
				},
			}})
			handler.ServeHTTP(underlying, httptest.NewRequest(http.MethodGet, "/stream", nil))
			if !errors.Is(observed, failure) {
				t.Fatalf("flush error = %v, want underlying error %v", observed, failure)
			}
			if writer.flushes != 1 || dual.legacyFlushes != 0 || writer.headerCalls != 1 || writer.status != http.StatusAccepted {
				t.Fatalf("flushes=%d legacy flushes=%d header calls=%d status=%d", writer.flushes, dual.legacyFlushes, writer.headerCalls, writer.status)
			}
		})
	}
}

func TestHTTPRouterFlushWithoutSupport(t *testing.T) {
	writer := &routerPlainWriter{}
	var observed error
	handler := newHTTPRouter([]httpRoute{{
		method: http.MethodGet,
		path:   "/stream",
		handler: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			observed = http.NewResponseController(w).Flush()
		},
	}})
	handler.ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/stream", nil))
	if !errors.Is(observed, http.ErrNotSupported) {
		t.Fatalf("flush error = %v, want http.ErrNotSupported", observed)
	}
	if writer.headerCalls != 1 || writer.status != http.StatusAccepted {
		t.Fatalf("header calls=%d status=%d", writer.headerCalls, writer.status)
	}
}

func TestHTTPRouterCommitsStreamHeadersOnce(t *testing.T) {
	for _, explicitStatus := range []bool{false, true} {
		name := "implicit status"
		wantStatus := http.StatusOK
		if explicitStatus {
			name, wantStatus = "explicit status", http.StatusAccepted
		}
		t.Run(name, func(t *testing.T) {
			writer := &routerLegacyFlushWriter{}
			handler := newHTTPRouter([]httpRoute{{
				method: http.MethodGet,
				path:   "/stream",
				handler: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					if explicitStatus {
						w.WriteHeader(wantStatus)
					}
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Fatalf("initial flush: %v", err)
					}
					if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
						t.Fatalf("write stream: %v", err)
					}
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Fatalf("body flush: %v", err)
					}
				},
			}})
			handler.ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/stream", nil))
			if writer.headerCalls != 1 || writer.status != wantStatus || writer.flushes != 2 || writer.body.String() != ": ping\n\n" {
				t.Fatalf("header calls=%d status=%d flushes=%d body=%q", writer.headerCalls, writer.status, writer.flushes, writer.body.String())
			}
		})
	}
}

func TestHTTPRouterPreservesFirstFinalStatus(t *testing.T) {
	handler := newHTTPRouter([]httpRoute{{
		method: http.MethodGet,
		path:   "/status",
		handler: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Before-Commit", "kept")
			w.WriteHeader(http.StatusCreated)
			w.Header().Set("X-After-Commit", "too late")
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, "created")
		},
	}})
	writer := httptest.NewRecorder()
	handler.ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/status", nil))
	response := writer.Result()
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated || response.Header.Get("X-Before-Commit") != "kept" || response.Header.Get("X-After-Commit") != "" {
		t.Fatalf("committed response = %d %v", response.StatusCode, response.Header)
	}
}

func TestHTTPRouterPreservesMaxBytesReaderLimit(t *testing.T) {
	const limit = 32
	for _, size := range []int{limit, limit + 1} {
		name := "at limit"
		if size > limit {
			name = "over limit"
		}
		t.Run(name, func(t *testing.T) {
			var data []byte
			var observed error
			handler := newHTTPRouter([]httpRoute{{
				method: http.MethodPost,
				path:   "/body",
				handler: func(w http.ResponseWriter, r *http.Request) {
					body := http.MaxBytesReader(w, r.Body, limit)
					defer body.Close()
					data, observed = io.ReadAll(body)
					if observed != nil {
						w.WriteHeader(http.StatusRequestEntityTooLarge)
						return
					}
					w.WriteHeader(http.StatusNoContent)
				},
			}})
			writer := httptest.NewRecorder()
			handler.ServeHTTP(writer, httptest.NewRequest(http.MethodPost, "/body", strings.NewReader(strings.Repeat("x", size))))
			if size == limit {
				if observed != nil || writer.Code != http.StatusNoContent || len(data) != limit {
					t.Fatalf("at limit: status=%d bytes=%d error=%v", writer.Code, len(data), observed)
				}
				return
			}
			var exceeded *http.MaxBytesError
			if !errors.As(observed, &exceeded) || exceeded.Limit != limit || writer.Code != http.StatusRequestEntityTooLarge || len(data) != limit {
				t.Fatalf("over limit: status=%d bytes=%d error=%v", writer.Code, len(data), observed)
			}
		})
	}
}

func TestHTTPRouterClosesOversizedModelRequest(t *testing.T) {
	// Keep only a small unread suffix beyond the 32 MiB application limit. A
	// writer that hides net/http's request-too-large notification would otherwise
	// let the server drain that suffix and reuse the HTTP/1 connection.
	const prefix = `{"model":"model","input":"`
	const suffix = `"}`
	padding := strings.Repeat("x", 32<<20)
	for _, kind := range []string{"net/http reference", "gin router"} {
		t.Run(kind, func(t *testing.T) {
			observed := make(chan error, 1)
			modelHandler := func(w http.ResponseWriter, r *http.Request) {
				_, err := parseInput(w, r, operation{protocol: "responses", name: "generate", suffix: "/responses"})
				observed <- err
				if err == nil {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				localError(w, "responses", http.StatusRequestEntityTooLarge, "payload_too_large")
			}
			var handler http.Handler
			if kind == "net/http reference" {
				mux := http.NewServeMux()
				mux.HandleFunc("POST /v1/responses", modelHandler)
				handler = mux
			} else {
				handler = newHTTPRouter([]httpRoute{{method: http.MethodPost, path: "/v1/responses", handler: modelHandler}})
			}
			server := httptest.NewServer(handler)
			defer server.Close()
			body := io.MultiReader(strings.NewReader(prefix), strings.NewReader(padding), strings.NewReader(suffix))
			request, err := http.NewRequest(http.MethodPost, server.URL+"/v1/responses", body)
			if err != nil {
				t.Fatal(err)
			}
			request.ContentLength = int64(len(prefix) + len(padding) + len(suffix))
			client := server.Client()
			client.Timeout = 15 * time.Second
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			wire, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case parseErr := <-observed:
				var exceeded *http.MaxBytesError
				if !errors.As(parseErr, &exceeded) || exceeded.Limit != 32<<20 {
					t.Fatalf("model parser error = %v, want 32 MiB MaxBytesError", parseErr)
				}
			default:
				t.Fatal("oversized request did not reach the model parser")
			}
			if response.StatusCode != http.StatusRequestEntityTooLarge || !response.Close || !bytes.Contains(wire, []byte(`"type":"payload_too_large"`)) {
				t.Fatalf("oversized response = status %d close %t body %q", response.StatusCode, response.Close, wire)
			}
		})
	}
}
