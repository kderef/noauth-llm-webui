package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"simple-llm-interface/util"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// conversation is the on-disk record for one thread: data/<client-id>/conversations/<id>.json.
type conversation struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Model     string    `json:"model,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Messages  []message `json:"messages"`
}

type conversationMeta struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	UpdatedAt time.Time `json:"updated_at"`
}

// store persists conversations per client. Identity is the X-Client-ID header
// (a UUID generated once by the browser); there is no real isolation — anyone on
// the LAN holding a client id can read that client's data (accepted per spec).
type store struct {
	mu      sync.Mutex // guards disk reads/writes only; never held across upstream streaming
	dataDir string
}

func newStore() *store {
	return &store{dataDir: util.EnvOr("DATA_DIR", "./data")}
}

// validID accepts path-safe ids (hex or UUID shape) so they can be used in file names.
func validID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F', c == '-':
		default:
			return false
		}
	}
	return true
}

// clientID returns the validated X-Client-ID, or "" when absent/invalid.
func clientID(r *http.Request) string {
	id := strings.TrimSpace(r.Header.Get("X-Client-ID"))
	if validID(id) {
		return id
	}
	return ""
}

func (st *store) convDir(clientID string) string {
	return filepath.Join(st.dataDir, clientID, "conversations")
}

// errNoConversation reports an update to a conversation that is not on disk.
var errNoConversation = errors.New("conversation does not exist")

// load returns the conversation, or (nil, false) when it does not exist.
func (st *store) load(clientID, convID string) (*conversation, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	conv, err := st.read(clientID, convID)
	return conv, err == nil
}

// save writes the conversation atomically (temp file + rename in the same dir).
func (st *store) save(clientID string, conv *conversation) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.write(clientID, conv)
}

// update applies fn to the stored conversation under a single lock, so concurrent
// changes (another turn, a title, a delete) cannot be overwritten by a stale copy.
// A missing conversation is an error when mustExist is set, else it is created.
func (st *store) update(clientID, convID string, mustExist bool, fn func(*conversation)) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	conv, err := st.read(clientID, convID)
	if errors.Is(err, os.ErrNotExist) {
		if mustExist {
			return errNoConversation
		}
		conv = &conversation{ID: convID, CreatedAt: time.Now()}
	} else if err != nil {
		return err // unreadable file: don't replace it with a new one
	}
	fn(conv)
	return st.write(clientID, conv)
}

// read loads one record; callers hold st.mu.
func (st *store) read(clientID, convID string) (*conversation, error) {
	raw, err := os.ReadFile(filepath.Join(st.convDir(clientID), convID+".json"))
	if err != nil {
		return nil, err
	}
	var conv conversation
	if err := json.Unmarshal(raw, &conv); err != nil {
		return nil, err
	}
	return &conv, nil
}

// write stores one record; callers hold st.mu.
func (st *store) write(clientID string, conv *conversation) error {
	dir := st.convDir(clientID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	raw, err := json.MarshalIndent(conv, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, conv.ID+".json.tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, conv.ID+".json"))
}

// list returns metadata for all of a client's conversations, newest first.
func (st *store) list(clientID string) ([]conversationMeta, error) {
	st.mu.Lock()
	defer st.mu.Unlock()

	entries, err := os.ReadDir(st.convDir(clientID))
	if errors.Is(err, os.ErrNotExist) {
		return []conversationMeta{}, nil // serialize as [], not null
	}
	if err != nil {
		return nil, err
	}

	metas := make([]conversationMeta, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(st.convDir(clientID), e.Name()))
		if err != nil {
			continue // skip unreadable/partial files rather than failing the whole list
		}
		var conv conversation
		if err := json.Unmarshal(raw, &conv); err != nil {
			continue
		}
		metas = append(metas, conversationMeta{ID: conv.ID, Title: conv.Title, UpdatedAt: conv.UpdatedAt})
	}
	sort.Slice(metas, func(i, j int) bool { return metas[i].UpdatedAt.After(metas[j].UpdatedAt) })
	return metas, nil
}

func (st *store) delete(clientID, convID string) error {
	st.mu.Lock()
	defer st.mu.Unlock()

	err := os.Remove(filepath.Join(st.convDir(clientID), convID+".json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) { // idempotent deletes keep the client simple
		return err
	}
	return os.RemoveAll(st.filesDir(clientID, convID))
}

// newConvID returns a random UUID-shaped id for a freshly created conversation.
func newConvID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6], b[8] = (b[6]&0x0f)|0x40, (b[8]&0x3f)|0x80 // UUID v4 version/variant bits
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// create persists an empty conversation up front (the "New chat" button) so the
// sidebar can list and select it immediately. Title stays empty until the first
// turn derives one.
func (st *store) create(clientID string) (*conversation, error) {
	id, err := newConvID()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	conv := &conversation{ID: id, CreatedAt: now, UpdatedAt: now, Messages: []message{}}
	if err := st.save(clientID, conv); err != nil {
		return nil, err
	}
	return conv, nil
}

// appendTurn appends the user messages and the assistant reply to a conversation.
// Titles are derived from the first user message. With mustExist, a conversation
// deleted since the turn started is not brought back (errNoConversation).
func (st *store) appendTurn(clientID, convID, model string, userMsgs []message, reply message, mustExist bool) error {
	if err := st.saveFiles(clientID, convID, userMsgs); err != nil {
		st.removeFiles(clientID, convID, userMsgs)
		return err
	}
	err := st.update(clientID, convID, mustExist, func(conv *conversation) {
		if conv.ID == "" {
			conv.ID = convID
		}
		if model != "" {
			conv.Model = model
		}

		for _, m := range userMsgs {
			conv.Messages = append(conv.Messages, message{Role: m.Role, Content: contentToString(m.Content), Files: m.Files, Time: m.Time})
		}
		if reply = assistantMessage(reply); reply.Content != "" {
			conv.Messages = append(conv.Messages, reply)
		}

		if conv.Title == "" {
			for _, m := range conv.Messages {
				if m.Role == "user" {
					conv.Title = deriveTitle(m.titleText())
					break
				}
			}
		}
		conv.UpdatedAt = time.Now()
	})
	if err != nil {
		st.removeFiles(clientID, convID, userMsgs)
	}
	return err
}

// titleText is what to name a chat after: the text, or else the first file.
func (m message) titleText() string {
	if text := contentToString(m.Content); text != "" || len(m.Files) == 0 {
		return text
	}
	return m.Files[0].Name
}

// assistantMessage tidies a finished reply for storage.
func assistantMessage(reply message) message {
	reply.Role = "assistant"
	reply.Content = strings.TrimSpace(contentToString(reply.Content))
	reply.Reasoning = strings.TrimSpace(reply.Reasoning)
	return reply
}

// errReplyChanged reports that the messages to replace are no longer as they were.
var errReplyChanged = errors.New("the conversation changed meanwhile")

// replaceReply puts a new reply after user message number turn, in place of all
// that follows it, but only while that still reads as old: another tab may have
// added a turn or regenerated a reply too. An empty new reply changes nothing.
func (st *store) replaceReply(clientID, convID, model string, turn int, old []message, reply message) error {
	reply = assistantMessage(reply)
	if reply.Content == "" {
		return nil
	}
	changed := false
	err := st.update(clientID, convID, true, func(conv *conversation) {
		end := turnEnd(conv.Messages, turn)
		if end < 0 || !slices.EqualFunc(conv.Messages[end:], old, sameMessage) {
			changed = true
			return
		}
		conv.Messages = append(conv.Messages[:end], reply)
		conv.Model = model
		conv.UpdatedAt = time.Now()
	})
	if err == nil && changed {
		return errReplyChanged
	}
	if err == nil {
		st.removeFiles(clientID, convID, old)
	}
	return err
}

func sameMessage(a, b message) bool {
	return a.Role == b.Role && contentToString(a.Content) == contentToString(b.Content) && a.Reasoning == b.Reasoning &&
		slices.EqualFunc(a.Files, b.Files, func(x, y storedFile) bool { return x.ID == y.ID })
}

// contentToString flattens a message body to plain text (string as-is; multimodal
// parts joined by their text). Image parts carry no text.
func contentToString(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case []any:
		var sb strings.Builder
		for _, p := range v {
			if pm, ok := p.(map[string]any); ok {
				if t, ok := pm["text"].(string); ok {
					if sb.Len() > 0 {
						sb.WriteString("\n")
					}
					sb.WriteString(t)
				}
			}
		}
		return sb.String()
	default:
		return ""
	}
}

func deriveTitle(content string) string {
	s := strings.TrimSpace(strings.NewReplacer("\n", " ", "\r", " ", "\t", " ").Replace(content))
	if s == "" {
		return "New chat"
	}
	r := []rune(s)
	if len(r) > 60 {
		return string(r[:57]) + "..."
	}
	return s
}

func (st *store) handleList(w http.ResponseWriter, r *http.Request) {
	cid := clientID(r)
	if cid == "" {
		http.Error(w, `{"error":"valid X-Client-ID header required"}`, http.StatusBadRequest)
		return
	}
	metas, err := st.list(cid)
	if err != nil {
		log.Printf("/api/conversations: list error: %v", err)
		http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"conversations": metas})
}

func (st *store) handleCreate(w http.ResponseWriter, r *http.Request) {
	cid := clientID(r)
	if cid == "" {
		http.Error(w, `{"error":"valid X-Client-ID header required"}`, http.StatusBadRequest)
		return
	}
	conv, err := st.create(cid)
	if err != nil {
		log.Printf("/api/conversations: create error: %v", err)
		http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, conv)
}

func (st *store) handleGet(w http.ResponseWriter, r *http.Request) {
	cid := clientID(r)
	convID := r.PathValue("id")
	if cid == "" || !validID(convID) {
		http.Error(w, `{"error":"valid X-Client-ID and id required"}`, http.StatusBadRequest)
		return
	}
	conv, ok := st.load(cid, convID)
	if !ok {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		return
	}
	writeJSON(w, conv)
}

func (st *store) handleDelete(w http.ResponseWriter, r *http.Request) {
	cid := clientID(r)
	convID := r.PathValue("id")
	if cid == "" || !validID(convID) {
		http.Error(w, `{"error":"valid X-Client-ID and id required"}`, http.StatusBadRequest)
		return
	}
	if err := st.delete(cid, convID); err != nil {
		log.Printf("/api/conversations: delete error: %v", err)
		http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
