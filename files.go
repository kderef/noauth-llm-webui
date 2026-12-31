package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// maxHistoryImages limits how many images go to the model per turn, as each costs
// up to about 2,000 tokens every time. The newest message always keeps all of its own.
const maxHistoryImages = 4

// storedFile is a file sent with a user message. Its content is kept in a folder
// next to the conversation's JSON file, which only has this description.
type storedFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Mime string `json:"mime"`
	Size int    `json:"size"`
	Doc  string `json:"doc,omitempty"` // for a scanned page or a picture in a document: the document's name
	data []byte // set while the file is only in memory, see attachUploads
}

// isImageMime reports whether a file goes to the model as an image. SVG is text.
func isImageMime(mime string) bool {
	return strings.HasPrefix(mime, "image/") && !strings.HasPrefix(mime, "image/svg")
}

// attachUploads adds the uploads to the last user message. They stay in the upload
// store until the turn is kept (dropUploads), so a failed send can be retried.
func attachUploads(req *chatRequest) error {
	var files []storedFile
	for i, id := range req.AttachmentIDs {
		u, ok := getUpload(id)
		if !ok {
			return fmt.Errorf("attachment %d not found or expired", i+1)
		}
		files = append(files, storedFile{ID: u.ID, Name: u.Name, Mime: u.Mime, Size: u.Size, Doc: u.Doc, data: u.Data})
	}
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			req.Messages[i].Files = files
			break
		}
	}
	return nil
}

// oldImages returns the ids of images to leave out: all but the newest
// maxHistoryImages, not counting against images in the last user message. The images
// of one document stay together: if the last is sent, so are the others.
func oldImages(msgs []message) map[string]bool {
	old := map[string]bool{}
	count, last := 0, true
	keep := false // the previous image, so the one after this, is sent
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != "user" {
			continue
		}
		doc := "" // the document that the previous image is from
		for j := len(msgs[i].Files) - 1; j >= 0; j-- {
			f := msgs[i].Files[j]
			if !isImageMime(f.Mime) {
				continue
			}
			if f.Doc == "" || f.Doc != doc {
				keep = last || count < maxHistoryImages
			}
			doc = f.Doc
			count++
			if !keep {
				old[f.ID] = true
			}
		}
		last = false
	}
	return old
}

// userContent builds what the model gets for a user message: images as data URIs,
// text files as fenced blocks. read fetches the content of a stored file.
func userContent(m message, old map[string]bool, read func(id string) ([]byte, error)) any {
	if len(m.Files) == 0 {
		return m.Content
	}
	var parts []any
	addText := func(s string) { parts = append(parts, map[string]any{"type": "text", "text": s}) }
	if text := contentToString(m.Content); text != "" {
		addText(text)
	}
	for _, f := range m.Files {
		if old[f.ID] {
			addText(fmt.Sprintf("[The image %q was sent here, but is left out because newer images followed. If you need it, ask the user to send it again.]", f.Name))
			continue
		}
		data := f.data
		if data == nil {
			var err error
			if data, err = read(f.ID); err != nil {
				log.Printf("stored file %s: %v", f.ID, err)
				addText(fmt.Sprintf("[The file %q was sent here, but is no longer available.]", f.Name))
				continue
			}
		}
		if isImageMime(f.Mime) {
			if f.Doc != "" {
				addText(f.Name + ":") // so that the model knows the page or image number
			}
			parts = append(parts, map[string]any{
				"type":      "image_url",
				"image_url": map[string]string{"url": fmt.Sprintf("data:%s;base64,%s", f.Mime, base64.StdEncoding.EncodeToString(data))},
			})
		} else {
			addText(fmt.Sprintf("\n\nAttachment: %s\n```\n%s\n```", f.Name, data))
		}
	}
	return parts
}

// filesDir holds the files of one conversation.
func (st *store) filesDir(clientID, convID string) string {
	return filepath.Join(st.convDir(clientID), convID+".files")
}

func (st *store) readFile(clientID, convID, fileID string) ([]byte, error) {
	if !validID(fileID) {
		return nil, errors.New("invalid file id")
	}
	return os.ReadFile(filepath.Join(st.filesDir(clientID, convID), fileID))
}

// saveFiles writes the files of messages that are about to be stored.
func (st *store) saveFiles(clientID, convID string, msgs []message) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	dir := st.filesDir(clientID, convID)
	for _, m := range msgs {
		for _, f := range m.Files {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, f.ID), f.data, 0o600); err != nil {
				return err
			}
		}
	}
	return nil
}

// removeFiles deletes the files of messages that are not, or no longer, stored.
func (st *store) removeFiles(clientID, convID string, msgs []message) {
	st.mu.Lock()
	defer st.mu.Unlock()
	dir := st.filesDir(clientID, convID)
	for _, m := range msgs {
		for _, f := range m.Files {
			if err := os.Remove(filepath.Join(dir, f.ID)); err != nil && !errors.Is(err, os.ErrNotExist) {
				log.Printf("remove stored file %s: %v", f.ID, err)
			}
		}
	}
	os.Remove(dir) // only succeeds when empty
}

func (st *store) handleFile(w http.ResponseWriter, r *http.Request) {
	cid, convID, fileID := clientID(r), r.PathValue("id"), r.PathValue("file")
	if cid == "" || !validID(convID) || !validID(fileID) {
		http.Error(w, `{"error":"valid X-Client-ID and ids required"}`, http.StatusBadRequest)
		return
	}
	conv, ok := st.load(cid, convID)
	if ok {
		for _, m := range conv.Messages {
			for _, f := range m.Files {
				if f.ID != fileID {
					continue
				}
				data, err := st.readFile(cid, convID, fileID)
				if err != nil {
					break
				}
				// Uploads name their own type, so never serve one as a page or script.
				mime := "text/plain; charset=utf-8"
				if isImageMime(f.Mime) {
					mime = f.Mime
				}
				w.Header().Set("Content-Type", mime)
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Cache-Control", "no-store") // a deleted chat must not linger
				w.Write(data)
				return
			}
		}
	}
	http.Error(w, `{"error":"file not found"}`, http.StatusNotFound)
}
