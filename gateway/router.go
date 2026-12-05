package main

import (
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
)

type httpRoute struct {
	method, path string
	handler      http.HandlerFunc
}

// Gin owns the gateway's exact, static routes; net/http still owns server
// lifecycle, request cancellation, and the proxy handlers' wire format.
func newHTTPRouter(routes []httpRoute) http.Handler {
	router := gin.New()
	router.RedirectTrailingSlash = false
	router.RedirectFixedPath = false
	router.HandleMethodNotAllowed = true
	_ = router.SetTrustedProxies(nil)

	// An empty mux preserves the standard library's path-cleaning redirects and
	// 404 responses without registering or dispatching any application routes.
	// This also follows the redirect policy of the Go version used to build us.
	fallback := http.NewServeMux()
	router.Use(func(c *gin.Context) {
		c.Writer = &httpWriter{ResponseWriter: c.Writer}
	})
	router.NoRoute(func(c *gin.Context) { fallback.ServeHTTP(c.Writer, c.Request) })
	router.NoMethod(func(c *gin.Context) {
		allowed := strings.Split(c.Writer.Header().Get("Allow"), ", ")
		slices.Sort(allowed)
		c.Writer.Header().Set("Allow", strings.Join(allowed, ", "))
		http.Error(c.Writer, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	})
	for _, route := range routes {
		handler := func(c *gin.Context) { route.handler(c.Writer, c.Request) }
		router.Handle(route.method, route.path, handler)
		if route.method == http.MethodGet {
			router.HEAD(route.path, handler)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ServeMux decodes each segment independently. Gin matches URL.Path,
		// where an escaped slash would otherwise become a segment separator.
		// None of our static routes accepts a slash inside a segment. Check
		// before Gin can infer a method match and set an incorrect Allow header.
		if strings.Contains(strings.ToLower(r.URL.EscapedPath()), "%2f") {
			fallback.ServeHTTP(w, r)
			return
		}
		router.ServeHTTP(w, r)
	})
}

// Gin defers WriteHeader and exposes only the error-free Flusher interface.
// Preserve net/http's immediate final headers and ResponseController errors,
// while keeping Gin's writer state in sync for its end-of-request flush.
type httpWriter struct{ gin.ResponseWriter }

func (w *httpWriter) Unwrap() http.ResponseWriter {
	// Remove Gin's wrapper only. ResponseController must still consult any
	// outer server wrapper before unwrapping further.
	return w.ResponseWriter.(interface{ Unwrap() http.ResponseWriter }).Unwrap()
}

func (w *httpWriter) WriteHeader(code int) {
	if w.Written() {
		return
	}
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		w.Unwrap().WriteHeader(code)
		return
	}
	w.ResponseWriter.WriteHeader(code)
	w.ResponseWriter.WriteHeaderNow()
}

func (w *httpWriter) FlushError() error {
	w.ResponseWriter.WriteHeaderNow()
	return http.NewResponseController(w.Unwrap()).Flush()
}

func (w *httpWriter) Flush() { _ = w.FlushError() }

func unwrapResponseWriter(w http.ResponseWriter) http.ResponseWriter {
	for {
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return w
		}
		w = unwrapper.Unwrap()
	}
}
