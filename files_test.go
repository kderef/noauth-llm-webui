package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// sendFiles sends one message with the given files ("name:mime:content") and
// returns what upstream got.
func sendFiles(t *testing.T, st *store, text string, files ...string) string {
	t.Helper()
	var ids []string
	for _, f := range files {
		p := strings.SplitN(f, ":", 3)
		_, id := upload(t, p[0], p[1], []byte(p[2]))
		ids = append(ids, id)
	}
	idJSON, _ := json.Marshal(ids)
	return capture(t, st, fmt.Sprintf(`{"model":"m","conversation_id":%q,"messages":[{"role":"user","content":%q}],"attachment_ids":%s}`, testConvID, text, idJSON))
}

func capture(t *testing.T, st *store, body string) string {
	t.Helper()
	url, payloads := scriptedUpstream(t, goodSSE)
	chatOnce(t, st, url, body)
	for range 400 { // the title is set in the background; let it finish
		if conv, ok := st.load(testClientID, testConvID); ok && conv.Title == "Title" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, p := range payloads() {
		if p["stream"] == true {
			raw, _ := json.Marshal(p["messages"])
			return string(raw)
		}
	}
	t.Fatal("no chat request reached upstream")
	return ""
}

func getFile(st *store, client, id string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /c/{id}/files/{file}", st.handleFile)
	r := httptest.NewRequest("GET", "/c/"+testConvID+"/files/"+id, nil)
	r.Header.Set("X-Client-ID", client)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func filesOnDisk(st *store) int {
	entries, _ := os.ReadDir(st.filesDir(testClientID, testConvID))
	return len(entries)
}

func TestFilesAreStoredAndResent(t *testing.T) {
	st := &store{dataDir: t.TempDir()}
	sendFiles(t, st, "look", "p.png:image/png:PIXELS", "n.txt:text/plain:some notes", "d.svg:image/svg+xml:<svg/>")

	m := storedMessages(t, st)[0]
	if m.Content != "look" || len(m.Files) != 3 {
		t.Fatalf("stored message = %+v", m)
	}
	for i, want := range []string{"image/png", "text/plain; charset=utf-8", "text/plain; charset=utf-8"} {
		w := getFile(st, testClientID, m.Files[i].ID)
		if w.Code != 200 || w.Header().Get("Content-Type") != want || w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("file %d: %d %v", i, w.Code, w.Header())
		}
	}
	if w := getFile(st, "11111111-1111-4111-8111-111111111111", m.Files[0].ID); w.Code != http.StatusNotFound {
		t.Errorf("other client: status %d", w.Code)
	}

	for name, sent := range map[string]string{
		"follow-up":  sendFiles(t, st, "and now?"),
		"regenerate": capture(t, st, `{"model":"m","conversation_id":"`+testConvID+`","regenerate_turn":1,"seen_turns":2}`),
	} {
		for _, want := range []string{"data:image/png;base64,UElYRUxT", "some notes", "svg/"} {
			if !strings.Contains(sent, want) {
				t.Errorf("%s: %q missing in %s", name, want, sent)
			}
		}
	}
	if filesOnDisk(st) != 3 {
		t.Errorf("%d files on disk after regenerating, want 3", filesOnDisk(st))
	}
}

func TestOnlyNewestImagesAreResent(t *testing.T) {
	st := &store{dataDir: t.TempDir()}
	img := func(n int) string { return fmt.Sprintf("i%d.png:image/png:x", n) }
	sendFiles(t, st, "a", img(1), img(2))
	sendFiles(t, st, "b", img(3), img(4), "keep.txt:text/plain:kept text")
	sent := sendFiles(t, st, "c", img(5))
	if n := strings.Count(sent, "image_url\":{"); n != maxHistoryImages {
		t.Errorf("%d images sent, want %d", n, maxHistoryImages)
	}
	if !strings.Contains(sent, `i1.png`) || strings.Contains(sent, "i2.png") || !strings.Contains(sent, "kept text") {
		t.Errorf("wrong files left out: %s", sent)
	}
	sent = sendFiles(t, st, "d", img(6), img(7), img(8), img(9), img(10), img(11))
	if n := strings.Count(sent, "image_url\":{"); n != 6 {
		t.Errorf("%d images sent, want all 6 of the new message", n)
	}
}

func TestScannedPagesStayTogether(t *testing.T) {
	scan := func(doc string, pages int) message {
		m := message{Role: "user"}
		for n := 1; n <= pages; n++ {
			m.Files = append(m.Files, storedFile{ID: fmt.Sprint(doc, n), Name: fmt.Sprintf("%s, page %d", doc, n), Mime: "image/jpeg", Doc: doc, data: []byte("x")})
		}
		return m
	}
	photo := func(id string) message {
		return message{Role: "user", Files: []storedFile{{ID: id, Mime: "image/png"}}}
	}
	text := message{Role: "user", Content: "q"}
	for name, c := range map[string]struct {
		msgs []message
		old  int
	}{
		"follow-up":              {[]message{scan("a", 10), text}, 0},
		"three photos later":     {[]message{scan("a", 10), photo("1"), photo("2"), photo("3"), text}, 0},
		"four photos later":      {[]message{scan("a", 10), photo("1"), photo("2"), photo("3"), photo("4"), text}, 10},
		"older scan":             {[]message{scan("a", 10), scan("b", 5), text}, 10},
		"older photo":            {[]message{photo("1"), scan("a", 10), text}, 1},
		"same scan twice":        {[]message{scan("a", 10), scan("a", 10), text}, 10},
		"scan in newest message": {[]message{photo("1"), scan("a", 10)}, 1},
	} {
		// The ids repeat in "same scan twice"; make them unique.
		for i, m := range c.msgs {
			for j := range m.Files {
				m.Files[j].ID += fmt.Sprint("-", i)
			}
		}
		if old := oldImages(c.msgs); len(old) != c.old {
			t.Errorf("%s: %d images left out, want %d: %v", name, len(old), c.old, old)
		}
	}
	raw, _ := json.Marshal(userContent(scan("letter.pdf", 2), nil, nil))
	if !strings.Contains(string(raw), "letter.pdf, page 2:") {
		t.Errorf("page not named: %s", raw)
	}
}

// The browser refuses module scripts that are served with another type.
func TestDocumentReadersAreServed(t *testing.T) {
	mux := newMux()
	for _, path := range []string{"/pdf.js", "/docx.js", "/vendor/pdfjs/pdf.min.mjs", "/vendor/pdfjs/pdf.worker.min.mjs", "/vendor/pdfjs/wasm/jbig2_nowasm_fallback.js"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") {
			t.Errorf("%s: %d %s", path, w.Code, w.Header().Get("Content-Type"))
		}
	}
}

func TestStoredFilesAreRemoved(t *testing.T) {
	st := &store{dataDir: t.TempDir()}
	sendFiles(t, st, "a", "1.txt:text/plain:one")
	sendFiles(t, st, "b", "2.txt:text/plain:two")
	capture(t, st, `{"model":"m","conversation_id":"`+testConvID+`","regenerate_turn":1,"seen_turns":2}`)
	if n := filesOnDisk(st); n != 1 {
		t.Errorf("%d files after dropping turn 2, want 1", n)
	}
	files := storedMessages(t, st)[0].Files
	if err := os.Remove(st.filesDir(testClientID, testConvID) + "/" + files[0].ID); err != nil {
		t.Fatal(err)
	}
	if sent := sendFiles(t, st, "c", "3.txt:text/plain:three"); !strings.Contains(sent, "no longer available") {
		t.Errorf("missing file not mentioned: %s", sent)
	}
	if err := st.delete(testClientID, testConvID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(st.filesDir(testClientID, testConvID)); !os.IsNotExist(err) {
		t.Errorf("files folder survived the delete: %v", err)
	}
	// A turn that finishes after its chat was deleted leaves nothing behind.
	msg := message{Role: "user", Content: "q", Files: []storedFile{{ID: "ab", data: []byte("x")}}}
	if err := st.appendTurn(testClientID, testConvID, "m", []message{msg}, message{Content: "a"}, true); err != errNoConversation {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(st.filesDir(testClientID, testConvID)); !os.IsNotExist(err) {
		t.Errorf("files folder left behind: %v", err)
	}
}

func TestFileOnlyMessage(t *testing.T) {
	st := &store{dataDir: t.TempDir()}
	sendFiles(t, st, "", "p.png:image/png:x")
	if reason := cannotRegenerate(storedMessages(t, st), 1, 1); reason != "" {
		t.Error(reason)
	}
	if got := (message{Content: "", Files: []storedFile{{Name: "p.png"}}}).titleText(); got != "p.png" {
		t.Errorf("title text = %q", got)
	}
	// The browser can't claim files of its own.
	sent := capture(t, st, `{"model":"m","conversation_id":"`+testConvID+`","messages":[{"role":"user","content":"x","files":[{"id":"aa","name":"fake"}]}]}`)
	if strings.Contains(sent, "fake") {
		t.Errorf("client-made file accepted: %s", sent)
	}
}
