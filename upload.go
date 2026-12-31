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
	"time"
)

const (
	maxUploadBytes = 2 << 20 // ~2 MB, matches PLAN.md cap
	// base64 inflates by 4/3; the rest is room for the JSON fields.
	maxUploadBodyBytes = maxUploadBytes/3*4 + 64<<10
	// Pending uploads across all clients, and how long an unsent one is kept.
	maxPendingBytes = 128 << 20
	uploadTTL       = time.Hour
)

type uploadRequest struct {
	Name string `json:"name"`
	Mime string `json:"mime"`
	Data string `json:"data"` // base64 of file contents (no data: prefix)
	Doc  string `json:"doc"`  // name of the document this image is from, if any
}

type uploadResponse struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Mime   string `json:"mime"`
	Size   int    `json:"size"`
	IsText bool   `json:"is_text"`
	Doc    string
	Data   []byte // kept server-side; inlined into the prompt on chat send
	added  time.Time
}

func handleUpload(w http.ResponseWriter, r *http.Request) {
	var req uploadRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if isTooLarge(err) {
			http.Error(w, `{"error":"file exceeds 2 MB limit"}`, http.StatusRequestEntityTooLarge)
			return
		}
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
		added:  time.Now(),
	}
	if req.Doc != "" {
		entry.Doc = sanitizeUploadName(req.Doc)
	}
	if !entry.IsText && !isImageMime(entry.Mime) {
		http.Error(w, `{"error":"only images and text files are supported"}`, http.StatusUnsupportedMediaType)
		return
	}

	if !addUpload(&entry) {
		http.Error(w, `{"error":"too many pending uploads, try again later"}`, http.StatusServiceUnavailable)
		return
	}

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
	printable := 0 // bytes >= 0x80 count too, to tolerate UTF-8 multibyte
	for _, b := range sample {
		if b == 0 {
			return false
		} else if b >= 0x20 || b == '\n' || b == '\r' || b == '\t' {
			printable++
		}
	}
	total := len(sample)
	return total > 0 && printable*10 >= total*9
}

// uploads is keyed by random id; values are deleted once a chat turn that
// references them is kept, or after uploadTTL. A crash loses pending uploads — accepted tradeoff,
// they're ephemeral attachments for the next message only.
var uploads = struct {
	mu sync.Mutex
	m  map[string]*uploadResponse
}{m: map[string]*uploadResponse{}}

// addUpload stores u, expiring old entries first. It reports false when the
// pending uploads would exceed maxPendingBytes.
func addUpload(u *uploadResponse) bool {
	uploads.mu.Lock()
	defer uploads.mu.Unlock()
	total := len(u.Data)
	for id, old := range uploads.m {
		if u.added.Sub(old.added) > uploadTTL {
			delete(uploads.m, id)
			continue
		}
		total += len(old.Data)
	}
	if total > maxPendingBytes {
		return false
	}
	uploads.m[u.ID] = u
	return true
}

func getUpload(id string) (*uploadResponse, bool) {
	uploads.mu.Lock()
	defer uploads.mu.Unlock()
	u, ok := uploads.m[id]
	return u, ok
}

func dropUploads(ids []string) {
	uploads.mu.Lock()
	defer uploads.mu.Unlock()
	for _, id := range ids {
		delete(uploads.m, id)
	}
}
