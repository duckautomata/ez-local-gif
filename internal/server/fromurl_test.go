package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/duckautomata/ez-local-gif/internal/fetch"
	"github.com/duckautomata/ez-local-gif/internal/recipe"
)

// storedFiles counts what the store holds: blobs, metas and temp files.
func storedFiles(t *testing.T, e *env) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(e.st.Root, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestSourceFromURL: the downloaded file becomes a source exactly like an
// upload of the same bytes — same hash, probed — under the link's name.
func TestSourceFromURL(t *testing.T) {
	gif := tinyGIF(t)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(gif) }))
	defer remote.Close()
	e := newEnv(t, Config{URLInput: fetch.ModeLAN}, nil)
	if e.tools.FFprobe == "" {
		t.Skip("ffprobe not available")
	}

	resp, body := e.postJSON(t, "/api/sources/from-url", map[string]string{"url": remote.URL + "/a/wave?token=x"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("from-url = %d %s", resp.StatusCode, body)
	}
	var src recipe.Source
	if err := json.Unmarshal(body, &src); err != nil {
		t.Fatal(err)
	}
	if src.Hash != hashOf(gif) || src.Name != "wave.gif" || src.Size != int64(len(gif)) || src.Info.Width == 0 {
		t.Errorf("source = %+v, want the GIF's hash, probed, named wave.gif", src)
	}
	resp, body = e.uploadFile(t, "other.gif", gif)
	var up recipe.Source
	if err := json.Unmarshal(body, &up); err != nil || resp.StatusCode != http.StatusOK || up.Hash != src.Hash {
		t.Errorf("upload of the same bytes = %d %s, want the same source", resp.StatusCode, body)
	}
}

// TestSourceFromURLRefusals: every refusal has its own status and a message,
// and leaves nothing in the store.
func TestSourceFromURLRefusals(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			io.WriteString(w, "<!doctype html><html></html>")
		case "/big":
			w.(http.Flusher).Flush() // no Content-Length
			io.WriteString(w, "GIF89a"+strings.Repeat("x", 5000))
		default:
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()

	for _, tc := range []struct {
		name   string
		mode   fetch.Mode
		url    string
		status int
		msg    string
	}{
		{"empty", fetch.ModeLAN, "", http.StatusBadRequest, "required"},
		{"file scheme", fetch.ModeLAN, "file:///etc/passwd", http.StatusBadRequest, "http and https"},
		{"private address by default", "", remote.URL + "/big", http.StatusBadRequest, "EZLG_URL_INPUT=lan"},
		{"web page", fetch.ModeLAN, remote.URL + "/page", http.StatusUnprocessableEntity, "web page"},
		{"missing", fetch.ModeLAN, remote.URL + "/nope", http.StatusUnprocessableEntity, "404"},
		{"over the upload limit", fetch.ModeLAN, remote.URL + "/big", http.StatusRequestEntityTooLarge, "upload limit"},
		{"switched off", fetch.ModeOff, remote.URL + "/big", http.StatusServiceUnavailable, "EZLG_URL_INPUT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, Config{URLInput: tc.mode, MaxUploadBytes: 1000}, nil)
			before := storedFiles(t, e)
			resp, body := e.postJSON(t, "/api/sources/from-url", map[string]string{"url": tc.url})
			if resp.StatusCode != tc.status || !strings.Contains(errorOf(t, body), tc.msg) {
				t.Errorf("= %d %s, want %d mentioning %q", resp.StatusCode, body, tc.status, tc.msg)
			}
			if n := storedFiles(t, e); n != before {
				t.Errorf("the store went from %d to %d files", before, n)
			}
			if got := capsFeatures(t, e)["urlInput"]; got != (tc.mode != fetch.ModeOff) {
				t.Errorf("features.urlInput = %v in mode %q", got, tc.mode)
			}
		})
	}
}

// TestSourceFromURLEnds: an endless download stops at the other server too —
// when the client cancels, and when this server shuts down.
func TestSourceFromURLEnds(t *testing.T) {
	for _, how := range []string{"client cancels", "server shuts down"} {
		t.Run(how, func(t *testing.T) {
			started, ended := make(chan struct{}), make(chan struct{})
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, "GIF89a"+strings.Repeat("x", 4096))
				w.(http.Flusher).Flush()
				close(started)
				<-r.Context().Done()
				close(ended)
			}))
			defer remote.Close()
			e := newEnv(t, Config{URLInput: fetch.ModeLAN}, nil)
			before := storedFiles(t, e)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			answered := make(chan int, 1)
			go func() {
				req, _ := http.NewRequestWithContext(ctx, "POST", e.srv.URL+"/api/sources/from-url", strings.NewReader(`{"url":"`+remote.URL+`"}`))
				req.Header.Set("Content-Type", "application/json")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					answered <- 0
					return
				}
				resp.Body.Close()
				answered <- resp.StatusCode
			}()
			<-started
			want := 0
			if how == "client cancels" {
				cancel()
			} else {
				want = http.StatusServiceUnavailable
				sctx, done := context.WithTimeout(context.Background(), 5*time.Second)
				defer done()
				if err := e.s.Shutdown(sctx); err != nil {
					t.Errorf("Shutdown: %v", err)
				}
			}
			select {
			case <-ended:
			case <-time.After(10 * time.Second):
				t.Fatal("the download is still running")
			}
			if got := <-answered; got != want {
				t.Errorf("answer = %d, want %d", got, want)
			}
			// The handler removes the partial file just after the connection ends.
			for deadline := time.Now().Add(5 * time.Second); storedFiles(t, e) != before; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("a partial download was left in the store")
				}
			}
		})
	}
}
