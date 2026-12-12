package fetch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

const gifBytes = "GIF89a\x01\x00\x01\x00\x00\x00\x00 rest of the file"

// serve runs h on a loopback server, which only ModeLAN may reach.
func serve(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

func wantKind(t *testing.T, err error, k Kind, substr string) {
	t.Helper()
	var fe *Error
	if !errors.As(err, &fe) {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}
	if fe.Kind != k || !strings.Contains(fe.Msg, substr) {
		t.Errorf("err = kind %d %q, want kind %d containing %q", fe.Kind, fe.Msg, k, substr)
	}
}

func read(t *testing.T, mode Mode, u string, limit int64) (string, string, error) {
	t.Helper()
	f, err := Open(context.Background(), mode, u, limit)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	return f.Name, string(b), err
}

func TestParseURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://host/a.gif?x=1":   "https://host/a.gif?x=1",
		"  http://host:81/a  ":     "http://host:81/a",
		"media.example.com/a.webp": "https://media.example.com/a.webp",
	} {
		u, err := ParseURL(in)
		if err != nil || u.String() != want {
			t.Errorf("ParseURL(%q) = %v, %v, want %s", in, u, err, want)
		}
	}
	for _, in := range []string{"", "   ", "file:///etc/passwd", "ftp://host/a.gif", "concat://a|b", "http://", "https:///a.gif",
		"http://ho st/", "http://host/%zz", "https://host/" + strings.Repeat("a", maxURLLen)} {
		if u, err := ParseURL(in); err == nil {
			t.Errorf("ParseURL(%.40q) = %v, want an error", in, u)
		} else {
			wantKind(t, err, BadURL, "")
		}
	}
}

func TestAllowedAddr(t *testing.T) {
	for _, tc := range []struct {
		ip          string
		public, lan bool
	}{
		{"93.184.216.34", true, true},
		{"2606:4700::1111", true, true},
		{"::ffff:93.184.216.34", true, true},
		{"64:ff9b::5db8:d822", true, true}, // NAT64 of a public address
		{"127.0.0.1", false, true},
		{"127.8.9.1", false, true},
		{"::1", false, true},
		{"10.0.0.5", false, true},
		{"172.17.0.1", false, true},
		{"192.168.1.1", false, true},
		{"::ffff:192.168.1.1", false, true},
		{"100.64.0.1", false, true},
		{"198.18.0.1", false, true},
		{"fd00::1", false, true},
		{"64:ff9b::c0a8:101", false, true}, // NAT64 of 192.168.1.1
		{"2002:c0a8:101::1", false, true},  // 6to4 of 192.168.1.1
		{"::7f00:1", false, true},          // IPv4-compatible 127.0.0.1
		{"0.0.0.0", false, false},
		{"::", false, false},
		{"169.254.169.254", false, false}, // cloud metadata
		{"::ffff:169.254.169.254", false, false},
		{"64:ff9b::a9fe:a9fe", false, false},
		{"fe80::1", false, false},
		{"224.0.0.1", false, false},
		{"ff02::1", false, false},
		{"255.255.255.255", false, true},
	} {
		ip := netip.MustParseAddr(tc.ip)
		if got := allowedAddr(ModePublic, ip); got != tc.public {
			t.Errorf("public %s = %v, want %v", tc.ip, got, tc.public)
		}
		if got := allowedAddr("", ip); got != tc.public {
			t.Errorf("zero mode %s = %v, want %v like public", tc.ip, got, tc.public)
		}
		if got := allowedAddr(ModeLAN, ip); got != tc.lan {
			t.Errorf("lan %s = %v, want %v", tc.ip, got, tc.lan)
		}
	}
}

func TestOpenDownloads(t *testing.T) {
	s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/gif")
		io.WriteString(w, gifBytes)
	})
	name, body, err := read(t, ModeLAN, s.URL+"/dir/my%20clip.gif?token=s3cret", 1<<20)
	if err != nil || name != "my clip.gif" || body != gifBytes {
		t.Errorf("got %q %q %v", name, body, err)
	}
	if _, _, err := read(t, ModeOff, s.URL, 0); err == nil {
		t.Error("ModeOff fetched")
	}
}

// Nothing may connect to a private address in the default mode, however the
// URL spells it; the server must never see the request.
func TestOpenBlocksPrivateAddresses(t *testing.T) {
	hit := false
	s := serve(t, func(w http.ResponseWriter, r *http.Request) { hit = true; io.WriteString(w, gifBytes) })
	u, _ := url.Parse(s.URL)
	for _, host := range []string{"127.0.0.1", "localhost", "[::ffff:127.0.0.1]", "[::ffff:7f00:1]"} {
		_, _, err := read(t, ModePublic, "http://"+host+":"+u.Port()+"/a.gif", 0)
		wantKind(t, err, Blocked, "EZLG_URL_INPUT=lan")
	}
	for _, mode := range []Mode{ModePublic, ModeLAN} { // no mode to suggest here
		_, _, err := read(t, mode, "http://169.254.169.254/latest/meta-data", 0)
		wantKind(t, err, Blocked, "cannot be loaded from")
	}
	if hit {
		t.Error("the private server received a request")
	}
}

// The check runs per connection, so a redirect cannot leave the allowed range.
func TestOpenChecksRedirectTargets(t *testing.T) {
	s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/meta":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
		case "/file":
			http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/ok":
			http.Redirect(w, r, "/real/name.gif", http.StatusFound)
		default:
			if ref := r.Header.Get("Referer"); ref != "" {
				t.Errorf("the redirect target was told the first URL: Referer %q", ref)
			}
			io.WriteString(w, gifBytes)
		}
	})
	_, _, err := read(t, ModeLAN, s.URL+"/meta", 0)
	wantKind(t, err, Blocked, "")
	_, _, err = read(t, ModeLAN, s.URL+"/file", 0)
	wantKind(t, err, Remote, "not a web address")
	_, _, err = read(t, ModeLAN, s.URL+"/loop", 0)
	wantKind(t, err, Remote, "too many times")
	if name, _, err := read(t, ModeLAN, s.URL+"/ok?token=s3cret", 0); err != nil || name != "name.gif" {
		t.Errorf("redirected name = %q, %v", name, err)
	}
}

func TestOpenRefusals(t *testing.T) {
	s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<!doctype html><title>x</title>")
		case "/hls":
			w.Header().Set("Content-Type", "video/mp4")
			io.WriteString(w, "#EXTM3U\n#\x01\x02\nhttp://10.0.0.1/secret.ts\n")
		case "/empty":
		case "/gone":
			http.Error(w, "x", http.StatusNotFound)
		case "/cut":
			w.Header().Set("Content-Length", "5000")
			io.WriteString(w, gifBytes+strings.Repeat("x", 600))
		}
	})
	for path, want := range map[string]string{
		"/page": "web page", "/hls": "not an image or video", "/empty": "empty file", "/gone": "404 Not Found", "/cut": "cut off",
	} {
		_, _, err := read(t, ModeLAN, s.URL+path+"?token=s3cret", 0)
		wantKind(t, err, Remote, want)
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: the message repeats the URL: %v", path, err)
		}
	}
	s.Close()
	if _, _, err := read(t, ModeLAN, s.URL+"/a?token=s3cret", 0); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("closed port: %v, want an error without the URL", err)
	}
}

func TestOpenSizeLimit(t *testing.T) {
	body := gifBytes + strings.Repeat("x", 2000)
	s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chunked" { // no Content-Length to refuse it by
			w.(http.Flusher).Flush()
		}
		io.WriteString(w, body)
	})
	for _, path := range []string{"/known", "/chunked"} {
		if _, got, err := read(t, ModeLAN, s.URL+path, int64(len(body))); err != nil || got != body {
			t.Errorf("%s at the limit: %d bytes, %v", path, len(got), err)
		}
		for _, limit := range []int64{int64(len(body)) - 1, 10} {
			_, _, err := read(t, ModeLAN, s.URL+path, limit)
			wantKind(t, err, TooLarge, "upload limit")
		}
	}
}

func TestOpenStallsAndCancel(t *testing.T) {
	defer func(d time.Duration) { stallTimeout = d }(stallTimeout)
	release := make(chan struct{})
	defer close(release)
	s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/body" {
			io.WriteString(w, gifBytes+strings.Repeat("x", 600))
			w.(http.Flusher).Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	stallTimeout = 200 * time.Millisecond
	for _, path := range []string{"/headers", "/body"} {
		_, _, err := read(t, ModeLAN, s.URL+path, 0)
		wantKind(t, err, Timeout, "too long")
	}

	// The caller's own cancellation is not reported as the other server's fault.
	stallTimeout = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	if _, err := Open(ctx, ModeLAN, s.URL+"/headers", 0); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestFileName(t *testing.T) {
	const webp = "RIFF\x00\x00\x00\x00WEBPVP8X"
	const avif = "\x00\x00\x00\x1cftypmif1\x00\x00\x00\x00mif1avifmiaf"
	for _, tc := range []struct{ path, disp, head, want string }{
		{"/a/clip.gif", "", gifBytes, "clip.gif"},
		{"/a/clip.gif", "", webp, "clip.webp"}, // the address lies about the format
		{"/a/clip.gifv", "", "\x00\x00\x00\x18ftypisom", "clip.mp4"},
		{"/media/F00dCafe", "", "\xff\xd8\xff\xe0", "F00dCafe.jpg"},
		{"/clip.v2", "", gifBytes, "clip.v2.gif"},
		{"/photo.JPEG", "", "\xff\xd8\xff\xe0", "photo.JPEG"},
		{"/x.avif", "", avif, "x.avif"},
		{"/x.mov", "", "\x00\x00\x00\x14ftypqt  ", "x.mov"},
		{"/x.mkv", "", "\x1a\x45\xdf\xa3....matroska", "x.mkv"},
		{"/", "", gifBytes, "download.gif"},
		{"/..", "", gifBytes, "download.gif"},
		{"/get", `attachment; filename="party time.gif"`, gifBytes, "party time.gif"},
		{"/get", `attachment; filename="../../etc/x.gif"`, gifBytes, "x.gif"},
		{"/get", `attachment; filename*=UTF-8''na%C3%AFve.gif`, gifBytes, "naïve.gif"},
	} {
		resp := &http.Response{Header: http.Header{}, Request: &http.Request{URL: &url.URL{Path: tc.path}}}
		if tc.disp != "" {
			resp.Header.Set("Content-Disposition", tc.disp)
		}
		if got := fileName(resp, []byte(tc.head)); got != tc.want {
			t.Errorf("%s %s = %q, want %q", tc.path, tc.disp, got, tc.want)
		}
	}
}

// Every video container the upload path reads is recognised; text never is.
func TestSniffExt(t *testing.T) {
	ts := strings.Repeat("G"+strings.Repeat("\x00", 187), 3)
	for head, want := range map[string]string{
		"\x89PNG\r\n\x1a\n": "png", "BM....": "bmp", "II*\x00": "tiff", "RIFF....AVI LIST": "avi",
		"FLV\x01": "flv", "\x30\x26\xb2\x75\x8e\x66\xcf\x11": "wmv", "\x00\x00\x01\xba": "mpg",
		"\x00\x00\x00\x08wide": "mov", "\x1a\x45\xdf\xa3 webm": "webm", ts: "ts",
		"": "", "G": "", "ffconcat version 1.0": "", "v=0\r\no=": "", "<?xml version": "", "ID3\x04": "",
	} {
		if got := sniffExt([]byte(head)); got != want {
			t.Errorf("sniffExt(%.20q) = %q, want %q", head, got, want)
		}
	}
}
