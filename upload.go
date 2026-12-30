package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
)

const maxUploadBytes = 2 << 20 // ~2 MB, matches PLAN.md cap

type uploadRequest struct {
	Name string `json:"name"`
	Mime string `json:"mime"`
	Data string `json:"data"` // base64 of file contents (no data: prefix)
}

type uploadResponse struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Mime   string `json:"mime"`
	Size   int    `json:"size"`
	IsText bool   `json:"is_text"`
	Data   []byte // kept server-side; inlined into the prompt on chat send
}

func handleUpload(w http.ResponseWriter, r *http.Request) {
	var req uploadRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
		return
	}

	raw, err := base64.StdEncoding.DecodeString(req.Data)
	if err != nil {
		http.Error(w, `{"error":"invalid base64 data"}`, http.StatusBadRequest)
		return
	}
	if len(raw) == 0 {
		http.Error(w, `{"error":"empty file"}`, http.StatusBadRequest)
		return
	}
	if len(raw) > maxUploadBytes {
		http.Error(w, `{"error":"file exceeds 2 MB limit"}`, http.StatusRequestEntityTooLarge)
		return
	}

	idBytes := make([]byte, 8)
	if _, err := rand.Read(idBytes); err != nil {
		http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
		return
	}
	id := hex.EncodeToString(idBytes)

	entry := uploadResponse{
		ID:     id,
		Name:   sanitizeUploadName(req.Name),
		Mime:   req.Mime,
		Size:   len(raw),
		Data:   raw,
		IsText: isTextMime(req.Mime) || looksLikeText(raw),
	}

	uploads.m[id] = &entry

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"id":      entry.ID,
		"name":    entry.Name,
		"mime":    entry.Mime,
		"size":    entry.Size,
		"is_text": entry.IsText,
	})
}

func sanitizeUploadName(name string) string {
	name = strings.TrimSpace(filepath.Base(name))
	if name == "" || name == "." || name == ".." {
		return "upload"
	}
	return name
}

var textMimePrefixes = []string{"text/", "application/json", "application/xml", "application/javascript", "application/x-sh"}

func isTextMime(mime string) bool {
	mime = strings.ToLower(strings.TrimSpace(mime))
	for _, p := range textMimePrefixes {
		if strings.HasPrefix(mime, p) {
			return true
		}
	}
	return false
}

// looksLikeText treats content as text if it has no NUL bytes and is mostly printable.
func looksLikeText(raw []byte) bool {
	sample := raw
	if len(sample) > 4096 {
		sample = sample[:4096]
	}
	printable, nonASCII := 0, 0
	for _, b := range sample {
		if b == 0 {
			return false
		} else if b >= 0x20 || b == '\n' || b == '\r' || b == '\t' {
			printable++
		} else {
			nonASCII++
		}
	}
	total := len(sample)
	return total > 0 && (printable+nonASCII)*5 >= total*9 // mostly printable, tolerate UTF-8 multibyte
}

// uploads is keyed by random id; values are consumed (and deleted) when a chat
// request references them. A crash loses pending uploads — accepted tradeoff,
// they're ephemeral attachments for the next message only.
var uploads = struct {
	mu sync.Mutex
	m  map[string]*uploadResponse
}{m: map[string]*uploadResponse{}}

func takeUpload(id string) (*uploadResponse, bool) {
	uploads.mu.Lock()
	defer uploads.mu.Unlock()
	u, ok := uploads.m[id]
	if ok {
		delete(uploads.m, id)
	}
	return u, ok
}
