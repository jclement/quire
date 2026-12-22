package api

import (
	"net/http"
	"testing"

	"github.com/jclement/quire/internal/service"
)

// TestDeleteCoversOnlyTheVersionSeen: a tab that is out of date must not
// delete what was saved since.
func TestDeleteCoversOnlyTheVersionSeen(t *testing.T) {
	ts := newTestServer(t)
	var doc service.Document
	url := ts.URL + "/api/v1/documents"
	doJSON(t, "POST", url, map[string]any{"type": "note", "title": "Plan", "markdown": "# Plan\n"}, http.StatusCreated, &doc)
	seen := doc.SHA256
	url += "/notes/plan.md"
	doJSON(t, "PUT", url, map[string]any{"markdown": "# Plan\n\nnewer\n", "base_sha256": seen}, http.StatusOK, &doc)

	doJSON(t, "DELETE", url+"?base_sha256="+seen, nil, http.StatusConflict, nil)
	doJSON(t, "GET", url, nil, http.StatusOK, nil)
	doJSON(t, "DELETE", url+"?base_sha256="+doc.SHA256, nil, http.StatusNoContent, nil)
	doJSON(t, "GET", url, nil, http.StatusNotFound, nil)
}
