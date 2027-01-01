package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

// fakeSite serves pages by path and lets fetch_url reach that server only.
func fakeSite(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	own := netip.MustParseAddrPort(srv.Listener.Addr().String())
	checkAddr = func(addr netip.AddrPort) error {
		if addr == own {
			return nil
		}
		return publicWebAddr(addr)
	}
	t.Cleanup(func() { checkAddr = publicWebAddr })
	return srv.URL
}

func fetchSSE(address string) string {
	return fmt.Sprintf(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"f1","function":{"name":"fetch_url","arguments":"{\"url\":\"%s\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\n", address)
}

func TestPublicWebAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"93.184.215.14:443": true, "93.184.215.14:80": true, "[2606:4700::1111]:443": true,
		"93.184.215.14:22": false, "127.0.0.1:80": false, "10.0.0.1:80": false, "192.168.1.1:80": false,
		"172.17.0.1:80": false, "169.254.169.254:80": false, "100.64.0.1:80": false, "0.0.0.0:80": false,
		"224.0.0.1:80": false, "255.255.255.255:80": false,
		"[::1]:80": false, "[::]:80": false, "[fe80::1%eth0]:80": false, "[fd00::1]:80": false,
		"[::ffff:192.168.1.1]:80": false, "[64:ff9b::c0a8:101]:80": false, "[2002:c0a8:101::1]:80": false,
	} {
		if got := publicWebAddr(netip.MustParseAddrPort(addr)) == nil; got != want {
			t.Errorf("%s allowed = %v, want %v", addr, got, want)
		}
	}
}

func TestFetchRefusesHomeNetwork(t *testing.T) {
	hit := false
	private := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer private.Close()
	site := fakeSite(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, private.URL, http.StatusFound) })

	_, port, _ := strings.Cut(strings.TrimPrefix(private.URL, "http://"), ":")
	for _, address := range []string{private.URL, "http://localhost:" + port, site + "/redirect"} {
		p := &pageReader{}
		p.note(address)
		if _, _, err := p.read(t.Context(), address); err != errAddress {
			t.Errorf("%s: err = %v", address, err)
		}
	}
	if hit {
		t.Error("the private server was contacted")
	}
}

func TestFetchOnlySeenAddresses(t *testing.T) {
	p := &pageReader{}
	p.note("See www.Example.com/News/ and https://example.org/köln?a=1.")
	for address, want := range map[string]bool{
		"https://example.com/News": true, "http://www.example.com/news/#top": true,
		"https://example.org/k%C3%B6ln?a=1": true, "https://example.org/köln?a=1": true,
		"https://example.com/news?secret=1": false, "https://secret.example.com/news": false, "https://evil.test/": false,
	} {
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.knows(u); got != want {
			t.Errorf("%s known = %v, want %v", address, got, want)
		}
	}
	// A refused address must not become a seen one through the error text.
	call := toolCall{Name: fetchToolName, Arguments: `{"url":"https://evil.test/?q=secret"}`}
	for range 2 {
		steps := runCalls(t.Context(), p, 1, []toolCall{call}, func(toolStep, bool) {})
		if !steps[0].Failed || strings.Contains(steps[0].Result, "evil.test") {
			t.Errorf("step = %+v", steps[0])
		}
	}
	for _, address := range []string{"file:///etc/passwd", "ftp://example.com/", "https://user:pw@example.com/news", "https://"} {
		if _, _, err := p.read(t.Context(), address); err == nil {
			t.Errorf("%s was accepted", address)
		}
	}
}

func TestFetchKinds(t *testing.T) {
	site := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latin":
			w.Header().Set("Content-Type", "text/html; charset=ISO-8859-1")
			w.Write([]byte("<p>K\xf6ln \x80 5"))
		case "/greek":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<meta charset=iso-8859-7><p>\xe1\xe2"))
		case "/plain":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "a <b> c")
		case "/pdf":
			w.Header().Set("Content-Type", "application/pdf")
			fmt.Fprint(w, "%PDF-1.7")
		case "/empty":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<div id=app></div><script>run()</script>")
		case "/long":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, strings.Repeat("ä", maxPageRunes+1))
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	})
	read := func(p *pageReader, path string) (string, error) {
		p.note(site + path)
		result, _, err := p.read(t.Context(), site+path)
		return result, err
	}
	for path, want := range map[string]string{"/latin": "Köln € 5", "/plain": "a <b> c", "/long": pageCutNote} {
		if got, err := read(&pageReader{}, path); err != nil || !strings.HasSuffix(got, want) {
			t.Errorf("%s = %.200q, %v", path, got, err)
		}
	}
	for path, want := range map[string]string{
		"/greek": "encoding", "/pdf": "file", "/empty": "JavaScript", "/loop": "reached", "/missing": "404",
	} {
		if got, err := read(&pageReader{}, path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s = %.200q, %v", path, got, err)
		}
	}
	// All pages of a reply share one limit.
	p := &pageReader{}
	for i := range 3 {
		if _, err := read(p, "/long"); (err == nil) != (i < 2) {
			t.Errorf("page %d: err = %v", i+1, err)
		}
	}
}

func TestHTMLText(t *testing.T) {
	title, text := htmlText(`<!DOCTYPE html><html><head><title>A &amp; B
 </title><style>p > a {}</style><script>if (a < b) "</p>"</script></head><body>
<nav><ul><li>Home<nav>x</nav></li></ul></nav><!-- <p>hidden --><H1 class="a>b">Big  <b>news</b></H1>
<p>1 < 2 &euro;&nbsp;5<br>next</p><ul><li>one</li><li></li><li>two</li></ul>
<table><tr><th>K</th><th>V</th></tr><tr><td>a</td><td>1</td></tr></table>
<pre>if x:
    y</pre><svg><title>icon</title></svg><footer>Imprint</footer></body>`)
	want := "# Big news\n\n1 < 2 € 5\nnext\n\n- one\n- two\n\nK | V |\na | 1 |\n\nif x:\n    y"
	if title != "A & B" || text != want {
		t.Errorf("title %q, text:\n%s\nwant:\n%s", title, text, want)
	}

	long := strings.Repeat("Story. ", 100)
	if _, text := htmlText("<div>Menu</div><main>" + long + "</main><div>Related</div>"); text != strings.TrimSpace(long) {
		t.Errorf("main not preferred: %q", text)
	}
	if _, text := htmlText("<nav>Menu<p>" + long); !strings.Contains(text, "Story.") {
		t.Errorf("unclosed nav swallowed the page: %q", text)
	}
	for _, broken := range []string{"", "<", "</", "<a", `<a href="`, "<!--", "<title>", "<script>", "a<", "<!", "</nav></pre></main>"} {
		htmlText(broken) // must not panic
	}
}

func FuzzHTMLText(f *testing.F) {
	f.Add(`<main><nav><pre a="b">x</title><svg/><h1>&amp;</h1></main>`)
	f.Fuzz(func(t *testing.T, doc string) { htmlText(doc) })
}

func TestPageInChat(t *testing.T) {
	site := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<title>T</title><p>"+strings.Repeat("word ", 1000)+"end")
	})
	up, seen := scriptedUpstream(t, fetchSSE(site+"/page"), answerSSE, answerSSE)
	st := seedChat(t, message{Content: "read " + site + "/page"})
	out := chatOnce(t, st, up, chatBody(`,"web_search":true`))
	if !strings.Contains(out, "event: done") || strings.Contains(out, `"failed":true`) {
		t.Errorf("events:\n%s", out)
	}
	msgs := storedMessages(t, st)
	step := msgs[len(msgs)-1].Steps[0]
	if len(step.Sources) != 1 || step.Sources[0].Title != "T" || !strings.HasSuffix(step.Result, "end") {
		t.Fatalf("step = %.300v", step)
	}

	pageSent := func(payload map[string]any) string {
		for _, m := range payload["messages"].([]any) {
			if m := m.(map[string]any); m["role"] == "tool" {
				return m["content"].(string)
			}
		}
		return ""
	}
	chatOnce(t, st, up, chatBody(""))                                             // the next turn has all of it
	chatOnce(t, st, up, fmt.Sprintf(`{"regenerate_turn":4,%s`, regenBody(4)[1:])) // also when done again
	chatOnce(t, st, up, chatBody(""))                                             // later ones a short version
	p := seen()
	for i, full := range map[int]bool{2: true, 3: true, 4: false} {
		if got := strings.HasSuffix(pageSent(p[i]), "end"); got != full {
			t.Errorf("request %d has the full page = %v, want %v", i, got, full)
		}
	}
	if msgs := storedMessages(t, st); !strings.HasSuffix(msgs[5].Steps[0].Result, "end") {
		t.Error("shortening changed the stored page")
	}
}
