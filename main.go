package main

import (
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"os"
)

//go:embed static
var staticFS embed.FS

func main() {
	host := envOr("HOST", "0.0.0.0")
	port := envOr("PORT", "6969")

	addr := host + ":" + port
	log.Printf("simple-llm-interface listening on http://%s", addr)
	if err := http.ListenAndServe(addr, newMux()); err != nil {
		log.Fatal(err)
	}
}

func newMux() *http.ServeMux {
	mux := http.NewServeMux()
	st := newStore()
	mux.HandleFunc("GET /healthz", handleHealth)
	mux.HandleFunc("GET /api/models", handleModels)
	mux.HandleFunc("POST /api/upload", handleUpload)
	mux.HandleFunc("POST /api/chat", func(w http.ResponseWriter, r *http.Request) {
		handleChat(w, r, st, envOr("RADIANCE_BASE_URL", "http://localhost:8000/v1"), os.Getenv("RADIANCE_API_KEY"))
	})
	mux.HandleFunc("GET /api/conversations", st.handleList)
	mux.HandleFunc("GET /api/conversations/{id}", st.handleGet)
	mux.HandleFunc("DELETE /api/conversations/{id}", st.handleDelete)

	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		log.Fatalf("embed: %v", err)
	}
	mux.Handle("/", http.FileServerFS(static))
	return mux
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
