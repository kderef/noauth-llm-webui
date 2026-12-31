package main

import (
	"bufio"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

//go:embed static
var staticFS embed.FS

func main() {
	if len(os.Args) > 1 && os.Args[1] == "wake-helper" {
		runWakeHelper() // see wake.go
		return
	}
	loadDotEnv(".env")
	if os.Getenv("API_KEY") == "" {
		log.Fatal("API_KEY is not set; see README.md")
	}

	host := envOr("HOST", "0.0.0.0")
	port := envOr("PORT", "6969")

	addr := host + ":" + port
	log.Printf("simple-llm-interface listening on http://%s", addr)
	if err := http.ListenAndServe(addr, newMux()); err != nil {
		log.Fatal(err)
	}
}

func newMux() http.Handler {
	mux := http.NewServeMux()
	st := newStore()
	mux.HandleFunc("GET /healthz", handleHealth)
	mux.HandleFunc("GET /api/models", handleModels)
	mux.HandleFunc("POST /api/upload", handleUpload)
	mux.HandleFunc("POST /api/online", newPresence().handleOnline)
	mux.HandleFunc("POST /api/chat", func(w http.ResponseWriter, r *http.Request) {
		handleChat(w, r, st, envOr("API_BASE_URL", "http://localhost:8000/v1"), os.Getenv("API_KEY"))
	})
	mux.HandleFunc("GET /api/conversations", st.handleList)
	mux.HandleFunc("POST /api/conversations", st.handleCreate)
	mux.HandleFunc("GET /api/conversations/{id}", st.handleGet)
	mux.HandleFunc("GET /api/conversations/{id}/files/{file}", st.handleFile)
	mux.HandleFunc("DELETE /api/conversations/{id}", st.handleDelete)

	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		log.Fatalf("embed: %v", err)
	}
	mux.Handle("/", http.FileServerFS(static))
	return logRequests(securityHeaders(mux))
}

// contentSecurityPolicy keeps rendered model output from running scripts or
// contacting other servers (e.g. a markdown image URL that carries chat text).
// Inline styles are allowed because index.html uses a <style> block.
const contentSecurityPolicy = "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy)
		next.ServeHTTP(w, r)
	})
}

// loggingResponseWriter records the status code for request logging.
type loggingResponseWriter struct {
	http.ResponseWriter
	status int
}

func (lrw *loggingResponseWriter) WriteHeader(status int) {
	lrw.status = status
	lrw.ResponseWriter.WriteHeader(status)
}

// Preserve http.Flusher for SSE streaming through the logging wrapper.
func (lrw *loggingResponseWriter) Flush() {
	if f, ok := lrw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		lrw := &loggingResponseWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(lrw, r)
		if r.URL.Path == "/api/online" && lrw.status == http.StatusOK {
			return // every open page sends these all the time
		}
		log.Printf("%s %s %d %s from %s", r.Method, r.URL.Path, lrw.status, time.Since(start).Round(time.Millisecond), remoteIP(r))
	})
}

func remoteIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// loadDotEnv reads KEY=VALUE lines from path and sets them as environment
// variables that are not already set. A missing file is fine; a malformed line
// aborts startup rather than silently running without its config.
func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return // no .env: rely on real environment variables
	}
	defer f.Close()

	if err := parseDotEnv(f, path); err != nil {
		log.Fatal(err)
	}
}

// parseDotEnv applies KEY=VALUE pairs from r; exported so tests can check the
// error behavior without killing the test process via log.Fatal.
func parseDotEnv(r io.Reader, path string) error {
	scanner := bufio.NewScanner(r)
	line := 0
	for scanner.Scan() {
		line++
		entry := strings.TrimSpace(scanner.Text())
		if entry == "" || strings.HasPrefix(entry, "#") {
			continue
		}
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			return fmt.Errorf("%s:%d: malformed line (want KEY=VALUE): %s", path, line, entry)
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		// Allow optional quotes around the value.
		if len(value) >= 2 && (value[0] == '\'' && value[len(value)-1] == '\'' ||
			value[0] == '"' && value[len(value)-1] == '"') {
			value = value[1 : len(value)-1]
		}
		if os.Getenv(key) != "" {
			continue // real environment wins over .env
		}
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("setenv %s: %w", key, err)
		}
	}
	return scanner.Err()
}
