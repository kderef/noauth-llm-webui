package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	maxPageBytes      = 3 << 20
	maxPageRunes      = 15000 // of one page, about 4,000 tokens
	maxReplyPageRunes = 30000 // of all pages read for one reply; models have 32k tokens or more
	oldPageRunes      = 1500  // of a page read for an earlier reply, since history is resent every turn
	fetchTimeout      = 15 * time.Second
	maxRedirects      = 5
)

const pageCutNote = "\n\n(The page is longer; the rest was left out.)"

var errAddress = errors.New("this address is not allowed: only public web pages can be read")

// checkAddr decides which addresses pages may be read from. Tests replace it to
// reach their own servers.
var checkAddr = publicWebAddr

// The checks run on the address actually being connected to, after the DNS lookup
// and for every redirect, so no host name can lead to the home network.
var pageClient = &http.Client{
	Transport: &http.Transport{
		Proxy: nil, // a proxy would connect on our behalf, past the check
		DialContext: (&net.Dialer{
			Timeout: 10 * time.Second,
			Control: func(_, address string, _ syscall.RawConn) error {
				addr, err := netip.ParseAddrPort(address)
				if err != nil {
					return errAddress
				}
				return checkAddr(addr)
			},
		}).DialContext,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     30 * time.Second,
		MaxIdleConns:        10,
	},
	CheckRedirect: func(_ *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return errors.New("too many redirects")
		}
		return nil
	},
}

// Ranges that netip's own checks don't cover. The IPv6 ones can carry an IPv4
// address inside, and so point at a private one.
var specialRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier NAT, also Tailscale
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("fec0::/10"),
}

func publicWebAddr(addr netip.AddrPort) error {
	ip := addr.Addr().Unmap().WithZone("")
	if addr.Port() != 80 && addr.Port() != 443 {
		return errAddress
	}
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return errAddress
	}
	for _, p := range specialRanges {
		if p.Contains(ip) {
			return errAddress
		}
	}
	// With IPv6, devices at home have public addresses too.
	own, err := net.InterfaceAddrs()
	if err != nil {
		return errAddress
	}
	for _, a := range own {
		if n, ok := a.(*net.IPNet); ok && n.Contains(ip.AsSlice()) {
			return errAddress
		}
	}
	return nil
}

// pageReader holds what fetch_url needs to know about the turn.
type pageReader struct {
	seen strings.Builder // text that addresses may come from
	used int             // runes of page text given to the model so far
}

// note adds text from the user, a search or a page. Never add the model's own
// words: a page could tell it to put parts of the chat into an address, and
// opening that would hand them to whoever runs the site.
func (p *pageReader) note(text string) {
	p.seen.WriteString(strings.ToLower(text))
	p.seen.WriteByte('\n')
}

// noteStep adds what a tool found. Calculated numbers are left out: the model
// chose them, and a plain number can be an address. Weather has no addresses.
func (p *pageReader) noteStep(s toolStep) {
	if !s.Failed && s.Name != calcToolName && s.Name != weatherToolName {
		p.note(s.Result)
	}
}

// knows reports whether the address was seen. Models tidy addresses up, so scheme,
// "www.", a final slash and the fragment don't count.
func (p *pageReader) knows(u *url.URL) bool {
	plain := *u
	plain.Fragment, plain.RawFragment = "", ""
	key := strings.TrimPrefix(strings.ToLower(plain.String()), u.Scheme+"://")
	key = strings.TrimRight(strings.TrimPrefix(key, "www."), "/")
	if strings.Contains(p.seen.String(), key) {
		return true
	}
	decoded, err := url.PathUnescape(key) // "/k%C3%B6ln" for a typed "/köln"
	return err == nil && strings.Contains(p.seen.String(), decoded)
}

// read fetches a web page and formats its text for the model. Errors never repeat
// the address: they would make it a seen one.
func (p *pageReader) read(ctx context.Context, address string) (string, []source, error) {
	address = strings.TrimSpace(address)
	if !strings.Contains(address, "://") {
		address = "https://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return "", nil, errors.New("fetch_url needs a complete http or https address")
	}
	if !p.knows(u) {
		return "", nil, errors.New("only addresses from the user, a search result or a page read before can be opened, " +
			"exactly as given; use web_search to find the page first")
	}
	left := min(maxPageRunes, maxReplyPageRunes-p.used)
	if left < 1000 {
		return "", nil, errors.New("no room left for more pages in this reply; answer from what you have")
	}

	title, text, err := fetchPage(ctx, u)
	if err != nil {
		return "", nil, err
	}
	n := utf8.RuneCountInString(text)
	if n > left {
		n = left
		text = string([]rune(text)[:left]) + pageCutNote
	}
	p.used += n
	if title == "" {
		title = u.Hostname()
	}
	return title + "\n" + u.String() + "\n\n" + text, []source{{Title: title, URL: u.String()}}, nil
}

// fetchPage downloads a page and returns its title and readable text.
func fetchPage(ctx context.Context, u *url.URL) (title, text string, err error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", "", errors.New("the address is invalid")
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; PageReader/1.0)")
	req.Header.Set("Accept", "text/html, application/xhtml+xml, text/plain;q=0.9, */*;q=0.5")

	resp, err := pageClient.Do(req)
	if err != nil {
		log.Printf("fetch_url: %v", err)
		switch {
		case errors.Is(err, errAddress):
			return "", "", errAddress
		case errors.Is(err, context.DeadlineExceeded):
			return "", "", errors.New("the page took too long to answer")
		}
		return "", "", errors.New("the page could not be reached")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("the site refused or has no such page (status %d)", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes))
	if err != nil {
		log.Printf("fetch_url: %v", err)
		return "", "", errors.New("the page could not be read completely")
	}
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = http.DetectContentType(body)
	}
	kind, params, _ := mime.ParseMediaType(contentType)
	isHTML := kind == "text/html" || kind == "application/xhtml+xml"
	isText := strings.HasPrefix(kind, "text/") || kind == "application/json" || strings.HasSuffix(kind, "+json") ||
		kind == "application/xml" || strings.HasSuffix(kind, "+xml")
	if !isHTML && !isText {
		return "", "", errors.New("this is a file, not a web page, so it can't be read")
	}

	charset := params["charset"]
	if charset == "" && isHTML {
		charset = metaCharset(body)
	}
	text, ok := decodeText(body, charset)
	if !ok {
		return "", "", errors.New("the page uses a text encoding that can't be read")
	}
	if isHTML {
		title, text = htmlText(text)
	}
	if text = strings.TrimSpace(text); text == "" {
		return "", "", errors.New("the page has no readable text, probably because it only works with JavaScript")
	}
	return title, text, nil
}

// clipOldPages shortens page texts of an earlier reply. The model can read a page
// again when it needs the rest.
func clipOldPages(steps []toolStep) []toolStep {
	out := make([]toolStep, len(steps))
	for i, s := range steps {
		if r := []rune(s.Result); s.Name == fetchToolName && len(r) > oldPageRunes {
			s.Result = string(r[:oldPageRunes]) + "\n\n(Shortened. Use fetch_url to read the page again if you need more.)"
		}
		out[i] = s
	}
	return out
}
