package server

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/vnovick/itervox/internal/attachments"
)

// attachments.go — files attached to a task or to a plan's conversation
// (internal/attachments): screenshots pasted or dropped into the
// dashboard, long pasted text, logs, PDFs.
//
//	POST   /api/v1/attachments?name=<file name>         operator  upload one file (raw body); staged until claimed
//	DELETE /api/v1/attachments/{id}                     operator  remove a staged upload
//	GET    /api/v1/issues/{identifier}/attachments      operator  the issue's files
//	GET    /api/v1/issues/{identifier}/attachments/{id} operator  one file
//
// An upload is staged: POST /api/v1/tasks, .../plan and .../plan/continue
// name it by id and claim it into their issue, where the planner and the
// issue's worker runs get a copy. The type comes from the bytes, never
// from what the client declared; a file is served with its own type, as an
// attachment unless it is an image, under a sandboxing CSP. Reads are
// operator scope: a file holds whatever the operator pasted. Contents are
// never logged.

// AttachmentsResponse is GET /api/v1/issues/{identifier}/attachments.
type AttachmentsResponse struct {
	Attachments []attachments.Attachment `json:"attachments"`
}

func (s *Server) attachmentsAvailable(w http.ResponseWriter) bool {
	if s.attachments == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "attachments are not available")
		return false
	}
	return true
}

// attachmentErrorInfo is the status, code, message and field (empty for
// none) an attachments error is written with; ok is false when err is not
// one.
func attachmentErrorInfo(err error) (status int, code, msg, field string, ok bool) {
	switch {
	case errors.Is(err, attachments.ErrTooLarge):
		return http.StatusRequestEntityTooLarge, "attachment_too_large", "a file can be at most " + strconv.Itoa(attachments.MaxBytes>>20) + " MiB", "attachments", true
	case errors.Is(err, attachments.ErrEmpty):
		return http.StatusBadRequest, "attachment_empty", "the file is empty", "attachments", true
	case errors.Is(err, attachments.ErrType):
		return http.StatusUnsupportedMediaType, "attachment_type", "only images (PNG, JPEG, GIF, WebP), PDFs and UTF-8 text can be attached", "attachments", true
	case errors.Is(err, attachments.ErrUnknown):
		return http.StatusBadRequest, "attachment_unknown", "an attached file expired or was removed: attach it again", "attachments", true
	case errors.Is(err, attachments.ErrIssueFull):
		return http.StatusConflict, "attachments_full", strings.TrimPrefix(attachments.ErrIssueFull.Error(), "attachments: "), "attachments", true
	case errors.Is(err, attachments.ErrStagingFull):
		return http.StatusConflict, "attachments_staging_full", "too many uploads are waiting; send or remove some first", "attachments", true
	case errors.Is(err, attachments.ErrTooMany):
		return http.StatusBadRequest, "attachments_too_many", strings.TrimPrefix(attachments.ErrTooMany.Error(), "attachments: "), "attachments", true
	case errors.Is(err, attachments.ErrInvalidID):
		return http.StatusBadRequest, "bad_request", "invalid attachment id", "attachments", true
	case errors.Is(err, attachments.ErrInvalidIdentifier):
		return http.StatusBadRequest, "bad_request", "invalid issue identifier", "", true
	}
	return 0, "", "", "", false
}

// writeAttachmentError maps an attachments error to a response; false
// when err is not one.
func writeAttachmentError(w http.ResponseWriter, err error) bool {
	status, code, msg, field, ok := attachmentErrorInfo(err)
	switch {
	case !ok:
		return false
	case field == "":
		writeError(w, status, code, msg)
	default:
		writeErrorWithField(w, status, code, msg, field)
	}
	return true
}

func (s *Server) handleUploadAttachment(w http.ResponseWriter, r *http.Request) {
	if !s.attachmentsAvailable(w) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, attachments.MaxBytes+1)
	a, err := s.attachments.Stage(r.URL.Query().Get("name"), r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			err = attachments.ErrTooLarge
		}
		if !writeAttachmentError(w, err) {
			writeError(w, http.StatusInternalServerError, "attachment_failed", "the file could not be kept")
			slog.Warn("attachments: upload failed", "error", err)
		}
		return
	}
	slog.Info("attachments: file staged", "id", a.ID, "type", a.Type, "bytes", a.Size)
	writeJSON(w, http.StatusCreated, a)
}

func (s *Server) handleDiscardAttachment(w http.ResponseWriter, r *http.Request) {
	if !s.attachmentsAvailable(w) {
		return
	}
	if err := s.attachments.Discard(chi.URLParam(r, "id")); err != nil {
		if !writeAttachmentError(w, err) {
			writeError(w, http.StatusInternalServerError, "attachment_failed", "the upload could not be removed")
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListAttachments(w http.ResponseWriter, r *http.Request) {
	if !s.attachmentsAvailable(w) {
		return
	}
	list, err := s.attachments.List(chi.URLParam(r, "identifier"))
	if err != nil {
		if !writeAttachmentError(w, err) {
			writeError(w, http.StatusInternalServerError, "attachments_unreadable", "the issue's attachments cannot be read")
		}
		return
	}
	if list == nil {
		list = []attachments.Attachment{}
	}
	writeJSON(w, http.StatusOK, AttachmentsResponse{Attachments: list})
}

func (s *Server) handleGetAttachment(w http.ResponseWriter, r *http.Request) {
	if !s.attachmentsAvailable(w) {
		return
	}
	f, err := s.attachments.Get(chi.URLParam(r, "identifier"), chi.URLParam(r, "id"))
	if errors.Is(err, attachments.ErrUnknown) {
		writeError(w, http.StatusNotFound, "not_found", "no such attachment")
		return
	}
	if err != nil {
		if !writeAttachmentError(w, err) {
			writeError(w, http.StatusInternalServerError, "attachments_unreadable", "the issue's attachments cannot be read")
		}
		return
	}
	data, err := s.attachments.Read(f)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "attachment_unreadable", "the file cannot be read")
		slog.Warn("attachments: read failed", "id", f.ID, "error", err)
		return
	}
	h := w.Header()
	contentType, disposition := f.Type, "attachment"
	switch {
	case f.IsImage():
		disposition = "inline"
	case f.Type == attachments.TypeText:
		contentType = "text/plain; charset=utf-8"
	}
	h.Set("Content-Type", contentType)
	h.Set("Content-Disposition", disposition+"; filename*=UTF-8''"+url.PathEscape(f.Name))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "private, max-age=3600")
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
