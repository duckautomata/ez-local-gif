// Package fetch downloads the media file behind a URL for the "load from a
// URL" input (POST /api/sources/from-url). Standard library only.
//
// The app has no login, and it usually runs inside a home or office network,
// so a fetch made on a user's behalf must not become a way to reach machines
// that are only meant to be reachable from the inside (SSRF). Three rules
// carry that:
//
//   - The address is checked when the connection is made, on the IP actually
//     dialed (net.Dialer.Control), not on the URL's text. That covers
//     redirects, host names that resolve to private addresses, names that
//     resolve differently the second time (DNS rebinding) and odd spellings
//     such as http://2130706433/ with one check. No proxy from the environment
//     is used: the check would then only see the proxy's address.
//   - The URL is never given to ffmpeg. This package returns bytes, and only
//     those of a file that opens with the signature of a known image or video
//     format: a playlist or script (HLS, DASH, SDP, ffconcat) would make
//     ffmpeg open further files of the sender's choosing.
//   - Only http and https, at most maxRedirects redirects.
//
// The server never logs the URL: links to media often carry access tokens.
package fetch

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"syscall"
	"time"
)

// Mode says which addresses may be fetched from (env EZLG_URL_INPUT).
type Mode string

// Modes. The zero value behaves like ModePublic.
const (
	ModePublic Mode = "public" // internet addresses only (default)
	ModeLAN    Mode = "lan"    // private and loopback addresses too
	ModeOff    Mode = "off"    // the feature is disabled
)

// ParseMode reads an EZLG_URL_INPUT value; "" is ModePublic. ok is false for
// an unknown value, and the mode is then ModeOff: a typo in a setting that
// restricts access must not widen it.
func ParseMode(s string) (m Mode, ok bool) {
	switch m := Mode(strings.ToLower(strings.TrimSpace(s))); m {
	case "":
		return ModePublic, true
	case ModePublic, ModeLAN, ModeOff:
		return m, true
	}
	return ModeOff, false
}

const (
	maxRedirects = 5
	// maxURLLen bounds the URL a client may send.
	maxURLLen = 8 << 10
	// headLen is how many leading bytes decide what the file is.
	headLen = 512
	// userAgent is sent instead of Go's default, which some hosts refuse.
	userAgent = "Mozilla/5.0 (compatible; media-fetch/1.0)"
)

// Timeouts, variables so tests can shorten them.
var (
	// connectTimeout bounds each connection attempt and the TLS handshake.
	connectTimeout = 15 * time.Second
	// stallTimeout ends a fetch that sends nothing for this long: no response
	// headers, or no further body bytes.
	stallTimeout = 30 * time.Second
	// totalTimeout bounds one fetch whatever its progress.
	totalTimeout = 30 * time.Minute
)

// Error is a fetch that failed for a reason the user can act on. Msg is shown
// to them and never contains the URL.
type Error struct {
	Kind Kind
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

// Kind classifies an Error.
type Kind int

// Kinds.
const (
	BadURL   Kind = iota // the URL itself is unusable
	Blocked              // the address may not be fetched from in this Mode
	Remote               // the other server failed, refused or sent something unusable
	TooLarge             // over the size limit
	Timeout              // the other server was too slow
)

func fail(k Kind, format string, args ...any) *Error {
	return &Error{Kind: k, Msg: fmt.Sprintf(format, args...)}
}

// What the dialer's address check returns: errBlocked for an address ModeLAN
// would allow, errNever for one no mode does.
var (
	errBlocked = errors.New("address is not allowed")
	errNever   = errors.New("address is never allowed")
)

// File is an open download. Read it to the end, then Close it. Read errors are
// *Error, except when the caller's context ended (its error is returned).
type File struct {
	// Name is the file name to store it under: from Content-Disposition, else
	// the URL's last path element, with an extension that fits the content.
	Name string

	r      io.Reader
	closer func()
}

func (f *File) Read(p []byte) (int, error) { return f.r.Read(p) }

// Close ends the download.
func (f *File) Close() error { f.closer(); return nil }

// ParseURL validates what the user typed. A missing scheme means https.
func ParseURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	switch {
	case raw == "":
		return nil, fail(BadURL, "url is required")
	case len(raw) > maxURLLen:
		return nil, fail(BadURL, "that URL is too long")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	// url.Parse errors quote the URL, so they are not passed on.
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fail(BadURL, "that is not a valid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" { // Parse lower-cases it
		return nil, fail(BadURL, "only http and https URLs can be loaded")
	}
	if u.Hostname() == "" {
		return nil, fail(BadURL, "that is not a valid URL")
	}
	return u, nil
}

// Open starts downloading rawURL and returns once the first bytes have shown
// that it is a media file. At most maxBytes are read (TooLarge beyond that).
func Open(ctx context.Context, mode Mode, rawURL string, maxBytes int64) (*File, error) {
	u, err := ParseURL(rawURL)
	if err != nil {
		return nil, err
	}
	if mode == ModeOff {
		return nil, fail(Blocked, "loading from a URL is switched off on this server")
	}

	parent := ctx
	ctx, cancelTotal := context.WithTimeout(ctx, totalTimeout)
	ctx, cancel := context.WithCancel(ctx)
	stall := time.AfterFunc(stallTimeout, cancel)
	tr := &http.Transport{
		Proxy: nil, // see the package comment
		DialContext: (&net.Dialer{
			Timeout: connectTimeout,
			Control: func(_, address string, _ syscall.RawConn) error { return checkAddress(mode, address) },
		}).DialContext,
		TLSHandshakeTimeout: connectTimeout,
		ForceAttemptHTTP2:   true,
		DisableCompression:  true, // media is compressed already; keep Content-Length
	}
	done := func() {
		stall.Stop()
		cancel()
		cancelTotal()
		tr.CloseIdleConnections()
	}
	ok := false
	defer func() {
		if !ok {
			done()
		}
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fail(BadURL, "that is not a valid URL")
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "*/*")
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return fail(Remote, "the link redirects too many times")
			}
			if s := req.URL.Scheme; s != "http" && s != "https" {
				return fail(Remote, "the link redirects to something that is not a web address")
			}
			req.Header.Del("Referer") // the first URL may carry a token
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, explain(parent, ctx, err)
	}
	defer func() {
		if !ok {
			resp.Body.Close()
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, fail(Remote, "the other server answered %s", statusText(resp.StatusCode))
	}
	if maxBytes > 0 && resp.ContentLength > maxBytes {
		return nil, tooLarge(maxBytes)
	}

	body := &bodyReader{r: resp.Body, left: maxBytes, limit: maxBytes, parent: parent, ctx: ctx, stall: stall}
	head := make([]byte, headLen)
	n, err := io.ReadFull(body, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	head = head[:n]
	if n == 0 {
		return nil, fail(Remote, "the link answered with an empty file")
	}
	if err := checkMedia(head, resp.Header.Get("Content-Type")); err != nil {
		return nil, err
	}
	ok = true
	return &File{
		Name: fileName(resp, head),
		r:    io.MultiReader(bytes.NewReader(head), body),
		closer: func() {
			resp.Body.Close()
			done()
		},
	}, nil
}

// bodyReader enforces the size limit, restarts the stall timer on every read
// and turns read errors into *Error.
type bodyReader struct {
	r           io.Reader
	left, limit int64 // limit <= 0: unlimited
	parent, ctx context.Context
	stall       *time.Timer
}

func (b *bodyReader) Read(p []byte) (int, error) {
	if b.limit > 0 && int64(len(p)) > b.left+1 {
		p = p[:b.left+1] // one byte over tells "exactly at the limit" from "more"
	}
	b.stall.Reset(stallTimeout)
	n, err := b.r.Read(p)
	// The caller may take its time between reads (disk): only waiting for the
	// other server counts as a stall.
	b.stall.Stop()
	if b.limit > 0 {
		if b.left -= int64(n); b.left < 0 {
			return 0, tooLarge(b.limit)
		}
	}
	if err != nil && err != io.EOF {
		err = explain(b.parent, b.ctx, err)
	}
	return n, err
}

// explain maps a transport error to an *Error without the URL in it. parent is
// the caller's context, ctx the fetch's own.
func explain(parent, ctx context.Context, err error) error {
	if perr := parent.Err(); perr != nil {
		return perr // the user cancelled, or the server is stopping
	}
	var (
		fe  *Error
		dns *net.DNSError
		ne  net.Error
	)
	switch {
	case errors.As(err, &fe):
		return fe
	case errors.Is(err, errBlocked):
		return fail(Blocked, "that address is on a private network; loading from it is switched off (EZLG_URL_INPUT=lan allows it)")
	case errors.Is(err, errNever):
		return fail(Blocked, "that address cannot be loaded from")
	case ctx.Err() != nil, errors.As(err, &ne) && ne.Timeout():
		return fail(Timeout, "the other server took too long to answer")
	case errors.As(err, &dns):
		return fail(Remote, "that host name could not be found")
	case errors.Is(err, io.ErrUnexpectedEOF):
		return fail(Remote, "the download was cut off before the end of the file")
	}
	// *url.Error quotes the URL; its cause does not.
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return fail(Remote, "the download failed: %v", err)
}

func tooLarge(limit int64) *Error {
	return fail(TooLarge, "the file behind that link is larger than the %d MB upload limit", limit>>20)
}

func statusText(code int) string {
	if t := http.StatusText(code); t != "" {
		return fmt.Sprintf("%d %s", code, t)
	}
	return fmt.Sprint(code)
}

// ---- address check --------------------------------------------------------------

// checkAddress vets the IP about to be dialed.
func checkAddress(mode Mode, address string) error {
	ap, err := netip.ParseAddrPort(address)
	switch {
	case err != nil, !allowedAddr(ModeLAN, ap.Addr()):
		return errNever
	case !allowedAddr(mode, ap.Addr()):
		return errBlocked
	}
	return nil
}

// nonPublic lists the special-purpose ranges netip has no predicate for
// (IANA special-purpose address registries).
var nonPublic = prefixes(
	"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24",
	"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
	"100::/64", "2001::/23", "2001:db8::/32", "3fff::/20", "5f00::/16", "fec0::/10",
	"64:ff9b:1::/48",
)

// IPv6 ranges that carry an IPv4 address: the bytes it starts at.
var (
	nat64  = netip.MustParsePrefix("64:ff9b::/96")
	sixTo4 = netip.MustParsePrefix("2002::/16")
	v4Comp = netip.MustParsePrefix("::/96")
)

func prefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// allowedAddr reports whether mode may connect to ip. Link-local addresses
// (cloud metadata services among them), multicast and the unspecified address
// are never allowed.
func allowedAddr(mode Mode, ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("")
	if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
		return false
	}
	if ip.Is6() && !ip.IsLoopback() {
		b := ip.As16()
		switch {
		case nat64.Contains(ip), v4Comp.Contains(ip):
			return allowedAddr(mode, netip.AddrFrom4([4]byte(b[12:16])))
		case sixTo4.Contains(ip):
			return allowedAddr(mode, netip.AddrFrom4([4]byte(b[2:6])))
		}
	}
	if mode == ModeLAN {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || !ip.IsGlobalUnicast() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// ---- content and name -------------------------------------------------------------

// checkMedia lets only files with a known image or video signature through
// (see the package comment). A web page gets its own message: the link to the
// page around a picture is the usual mistake.
func checkMedia(head []byte, contentType string) error {
	if sniffExt(head) != "" {
		return nil
	}
	declared, _, _ := mime.ParseMediaType(contentType)
	if strings.HasPrefix(http.DetectContentType(head), "text/html") || declared == "text/html" || declared == "application/xhtml+xml" {
		return fail(Remote, "that link is a web page, not a media file; use the address of the image or video itself")
	}
	return fail(Remote, "that link is not an image or video in a format this app reads")
}

// fileName picks the name to store the download under. Links often lie about
// the format (a ".gif" address that serves WebP) or have no extension at all,
// and ffmpeg trusts image extensions, so a recognised signature wins.
func fileName(resp *http.Response, head []byte) string {
	name := ""
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		name = lastElement(params["filename"])
	}
	if name == "" && resp.Request != nil {
		name = lastElement(resp.Request.URL.Path) // after redirects; already unescaped
	}
	if name == "" {
		name = "download"
	}
	ext := sniffExt(head)
	have := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	if sameFormat(have, ext) {
		return name
	}
	if mediaExts[have] {
		name = strings.TrimSuffix(name, path.Ext(name))
	}
	return name + "." + ext
}

func lastElement(s string) string {
	s = strings.TrimRight(s, `/\`)
	if i := strings.LastIndexAny(s, `/\`); i >= 0 {
		s = s[i+1:]
	}
	if s = strings.TrimSpace(s); s == "." || s == ".." {
		return ""
	}
	return s
}

// mediaExts are the extensions fileName replaces when they contradict the
// content; anything else after a dot is part of the name ("clip.v2").
var mediaExts = map[string]bool{
	"gif": true, "webp": true, "png": true, "apng": true, "jpg": true, "jpeg": true, "avif": true,
	"bmp": true, "tif": true, "tiff": true, "mp4": true, "m4v": true, "mov": true, "webm": true,
	"mkv": true, "avi": true, "gifv": true, "flv": true, "wmv": true, "mpg": true, "mpeg": true,
	"ts": true, "mts": true, "m2ts": true, "ogv": true,
}

// sameFormat reports whether extension have is a usable name for content ext.
func sameFormat(have, ext string) bool {
	group := func(e string) string {
		switch e {
		case "jpeg":
			return "jpg"
		case "apng":
			return "png"
		case "tif":
			return "tiff"
		case "m4v", "mov":
			return "mp4"
		case "mkv":
			return "webm"
		case "mpeg":
			return "mpg"
		case "mts", "m2ts":
			return "ts"
		case "asf":
			return "wmv"
		case "ogg":
			return "ogv"
		}
		return e
	}
	return group(have) == group(ext)
}

// sniffExt names the format whose signature opens head, "" when unknown.
func sniffExt(head []byte) string {
	has := func(s string) bool { return bytes.HasPrefix(head, []byte(s)) }
	at := func(off int, s string) bool { return len(head) >= off+len(s) && string(head[off:off+len(s)]) == s }
	switch {
	case has("\x89PNG\r\n\x1a\n"):
		return "png"
	case has("\xff\xd8\xff"):
		return "jpg"
	case has("GIF87a"), has("GIF89a"):
		return "gif"
	case has("RIFF") && at(8, "WEBP"):
		return "webp"
	case has("RIFF") && at(8, "AVI "):
		return "avi"
	case has("BM"):
		return "bmp"
	case has("II*\x00"), has("MM\x00*"):
		return "tiff"
	case at(4, "ftyp"):
		return ftypExt(head)
	case at(4, "moov"), at(4, "mdat"), at(4, "wide"), at(4, "free"), at(4, "skip"):
		return "mov" // QuickTime files from before the ftyp box
	case has("FLV\x01"):
		return "flv"
	case has("\x30\x26\xb2\x75\x8e\x66\xcf\x11"):
		return "wmv"
	case has("\x00\x00\x01\xba"), has("\x00\x00\x01\xb3"):
		return "mpg"
	case at(0, "G") && at(188, "G") && at(376, "G"), at(4, "G") && at(196, "G") && at(388, "G"):
		return "ts" // sync byte 0x47 of every 188- (or 192-) byte packet
	case has("OggS"):
		return "ogv"
	case has("\x1a\x45\xdf\xa3"):
		if bytes.Contains(head, []byte("webm")) {
			return "webm"
		}
		return "mkv"
	}
	return ""
}

// ftypExt names an ISO media file by its brands. AVIF often declares a generic
// major brand ("mif1") and itself only among the compatible ones.
func ftypExt(head []byte) string {
	end := len(head)
	if size := int64(binary.BigEndian.Uint32(head)); size >= 16 && size < int64(end) {
		end = int(size)
	}
	for off := 8; off+4 <= end; off += 4 {
		if b := string(head[off : off+4]); b == "avif" || b == "avis" {
			return "avif"
		}
	}
	if len(head) >= 12 && string(head[8:12]) == "qt  " {
		return "mov"
	}
	return "mp4"
}
