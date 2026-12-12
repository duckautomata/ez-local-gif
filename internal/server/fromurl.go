package server

// Load a source from a URL (2026-12-12): POST /api/sources/from-url. The
// download itself, and everything that keeps it from reaching places it must
// not, is package fetch; this handler stores what comes back exactly like an
// upload of the same bytes.

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/duckautomata/ez-local-gif/internal/fetch"
)

// urlInputOffMsg answers the endpoint while the feature is switched off.
const urlInputOffMsg = "loading from a URL is switched off on this server (EZLG_URL_INPUT)"

// fromURLRequest is the body of POST /api/sources/from-url.
type fromURLRequest struct {
	URL string `json:"url"`
}

// handleSourceFromURL answers POST /api/sources/from-url: the file behind the
// URL is downloaded into the blob store (sha256 dedupe, the upload size limit)
// and answered as a recipe.Source through the usual upload tail. The download
// ends when the client goes away or the server shuts down; a partial file is
// never kept (store.PutBlob). The URL is not logged: it may carry a token.
func (s *Server) handleSourceFromURL(w http.ResponseWriter, r *http.Request) {
	var req fromURLRequest
	if !decodeJSON(w, r, &req, "from-url request") {
		return
	}
	if s.cfg.URLInput == fetch.ModeOff {
		writeError(w, http.StatusServiceUnavailable, urlInputOffMsg)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)() // a download never holds up Shutdown

	f, err := fetch.Open(ctx, s.cfg.URLInput, req.URL, s.cfg.MaxUploadBytes)
	if err != nil {
		s.fetchFailed(w, r, err)
		return
	}
	defer f.Close()
	blob, err := s.st.PutBlob(f, f.Name)
	if err != nil {
		s.fetchFailed(w, r, err)
		return
	}
	s.answerSource(w, r, blob, s.probeFile)
}

// fetchFailed maps a failed download onto HTTP. Trouble with the other server
// is a 422, like an upload that cannot be read: the request was fine, what it
// points at is not — and, unlike a 502, a reverse proxy passes it on with the
// explanation in the body.
func (s *Server) fetchFailed(w http.ResponseWriter, r *http.Request, err error) {
	var fe *fetch.Error
	switch {
	case errors.As(err, &fe):
		status := http.StatusUnprocessableEntity
		switch fe.Kind {
		case fetch.BadURL, fetch.Blocked:
			status = http.StatusBadRequest
		case fetch.TooLarge:
			status = http.StatusRequestEntityTooLarge
		case fetch.Timeout:
			status = http.StatusGatewayTimeout
		}
		writeError(w, status, fe.Msg)
	case r.Context().Err() != nil:
		// client went away; nobody is listening
	case s.shuttingDown():
		writeError(w, http.StatusServiceUnavailable, "the server is shutting down")
	default:
		log.Printf("server: from-url: %v", err)
		writeError(w, http.StatusInternalServerError, "loading the URL failed: "+errText(err))
	}
}
