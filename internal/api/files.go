// Attachment upload and vault-file serving.
package api

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/jclement/quire/internal/service"
)

// maxUploadBytes caps a multipart request body: the service's 50MB
// attachment limit plus room for the form around it. ParseMultipartForm's
// own argument only bounds what is held in memory — the rest spills to temp
// files with no limit at all — so without this a single request could fill
// the disk.
const maxUploadBytes = 64 << 20

// parseUpload reads a multipart form within maxUploadBytes, answering the
// request itself (413 or 400) and returning false when it cannot.
func parseUpload(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	err := r.ParseMultipartForm(maxUploadBytes)
	if err == nil {
		return true
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeError(w, http.StatusRequestEntityTooLarge, "VALIDATION_ERROR",
			fmt.Sprintf("upload is over %dMB", maxUploadBytes>>20))
		return false
	}
	writeError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid multipart form")
	return false
}

func (s *Server) handleUploadAttachment(w http.ResponseWriter, r *http.Request) {
	if !parseUpload(w, r) {
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "VALIDATION_ERROR", `missing "file" form field`)
		return
	}
	defer file.Close()

	att, err := s.svc(r).SaveAttachment(r.Context(), header.Filename, file)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeData(w, http.StatusCreated, att)
}

// handleCapture is the one-gesture mobile capture: multipart form with an
// optional "file" (photo of the permission slip) and optional "text", "due",
// "defer" fields → an inbox task in today's daily note with the image
// attached inline. Either text or file must be present.
func (s *Server) handleCapture(w http.ResponseWriter, r *http.Request) {
	if !parseUpload(w, r) {
		return
	}
	var att service.Attachment
	if file, header, err := r.FormFile("file"); err == nil {
		defer file.Close()
		att, err = s.svc(r).SaveAttachment(r.Context(), header.Filename, file)
		if err != nil {
			writeServiceError(w, err)
			return
		}
	}
	task, err := s.svc(r).CreateTaskWithAttachment(
		r.FormValue("text"), r.FormValue("due"), r.FormValue("defer"), att)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeData(w, http.StatusCreated, task)
}

// svgCSP is what an SVG served from the vault may do: no script, no network.
// Inline styles, data: fonts and data: images are what an Excalidraw render
// is made of, and none of them can reach out of the file. sandbox puts the
// document in an opaque origin, so even a script that got past the policy
// could not read quire's cookies or call its API.
const svgCSP = "default-src 'none'; style-src 'unsafe-inline'; font-src data:; img-src data:; sandbox"

// fileCSP is every other vault file's policy: no script, no subresources,
// opaque origin.
const fileCSP = "default-src 'none'; sandbox"

// inlineTypes are the files a browser may render in place: formats that
// cannot run script in quire's origin. Keyed by lower-cased extension,
// because the vault usually sits on a case-insensitive filesystem — a file
// uploaded as x.svg is just as readable as x.SVG, and a case-sensitive
// check served that spelling under the system's type with no policy.
//
// An allowlist, not a denylist: the system MIME table maps .xhtml, .xml,
// .xsl and friends to types browsers will happily execute, and the
// denylist this replaced caught only text/html.
var inlineTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".avif": "image/avif",
	".heic": "image/heic",
	".bmp":  "image/bmp",
	".ico":  "image/x-icon",
	".svg":  "image/svg+xml", // script is stopped by svgCSP
	".pdf":  "application/pdf",
	".txt":  "text/plain; charset=utf-8",
	".mp3":  "audio/mpeg",
	".m4a":  "audio/mp4",
	".wav":  "audio/wav",
	".ogg":  "audio/ogg",
	".mp4":  "video/mp4",
	".mov":  "video/quicktime",
	".webm": "video/webm",
}

// handleServeFile serves a vault file's bytes for <img> tags, links and
// downloads. Every response carries nosniff and a sandboxing policy; files
// outside inlineTypes are sent as downloads so they never render at all.
func (s *Server) handleServeFile(w http.ResponseWriter, r *http.Request) {
	rel := r.PathValue("path")
	if strings.HasSuffix(strings.ToLower(rel), ".md") {
		writeError(w, http.StatusBadRequest, "VALIDATION_ERROR", "markdown is served by the documents API")
		return
	}
	data, err := s.svc(r).ReadAttachment(rel)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	h := w.Header()
	ext := strings.ToLower(path.Ext(rel))
	ctype, inline := inlineTypes[ext]
	switch {
	case !inline:
		ctype = "application/octet-stream"
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(rel)}))
		h.Set("Content-Security-Policy", fileCSP)
	case ext == ".svg":
		h.Set("Content-Security-Policy", svgCSP)
	case ext == ".pdf":
		// No sandbox here: browsers' built-in PDF viewers refuse to run in
		// a sandboxed document, and they render in their own process, not
		// quire's origin, so the SPA's policy (set by securityHeaders) is
		// enough.
	default:
		h.Set("Content-Security-Policy", fileCSP)
	}
	h.Set("Content-Type", ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(data)
}

// handleCaptureNote files a line of prose in today's daily note — the
// half of capture that is not an action.
func (s *Server) handleCaptureNote(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string `json:"text"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	doc, err := s.svc(r).CaptureNote(body.Text)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeData(w, http.StatusCreated, doc)
}
