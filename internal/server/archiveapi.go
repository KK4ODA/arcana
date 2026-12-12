package server

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/KK4ODA/arcana/internal/app"
	"github.com/KK4ODA/arcana/internal/catalog"
	"github.com/KK4ODA/arcana/internal/integration"
	"github.com/KK4ODA/arcana/internal/library"
)

// Internet Archive: search and add items (ADR-0031). Searching contacts
// archive.org from this computer, so it is for the host and signed-in
// administrators; adding changes the library, which guardMutations already
// limits to them.
func (s *Server) registerArchive(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/archive/search", s.adminOnly(s.withApp(s.handleArchiveSearch)))
	mux.HandleFunc("POST /api/archive/items", s.withApp(s.handleArchiveAdd))
	mux.HandleFunc("GET /api/archive/suggestions", s.adminOnly(s.withApp(s.handleArchiveSuggestions)))
	mux.HandleFunc("POST /api/archive/suggestions/{id}/{decision}", s.withApp(s.handleArchiveDecision))
}

func archiveErrStatus(err error) int {
	switch {
	case errors.Is(err, app.ErrArchiveOff):
		return http.StatusConflict
	case errors.Is(err, catalog.ErrNotFound):
		return http.StatusNotFound
	}
	if st := errStatus(err); st != http.StatusInternalServerError {
		return st
	}
	// Most other failures are a refused or unopenable item, or archive.org
	// not answering.
	return http.StatusBadGateway
}

func (s *Server) handleArchiveSearch(w http.ResponseWriter, r *http.Request, a *app.App) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	hits, total, err := a.ArchiveSearch(r.Context(), catalog.SearchQuery{
		Text: q.Get("q"), MediaType: q.Get("media"), Collection: q.Get("collection"),
		IncludeUnlicensed: q.Get("unlicensed") == "1", Page: page,
	})
	if err != nil {
		st := archiveErrStatus(err)
		if strings.HasPrefix(err.Error(), "enter words") || strings.HasPrefix(err.Error(), "unknown media") || strings.HasPrefix(err.Error(), "invalid collection") {
			st = http.StatusBadRequest
		}
		writeError(w, st, err.Error())
		return
	}
	if hits == nil {
		hits = []app.ArchiveHit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": hits, "total": total})
}

func (s *Server) handleArchiveAdd(w http.ResponseWriter, r *http.Request, a *app.App) {
	var req struct {
		Ref      string `json:"ref"`
		Download bool   `json:"download"`
	}
	if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Ref) == "" {
		writeError(w, http.StatusBadRequest, "give an archive.org link or identifier")
		return
	}
	res, status, err := a.ArchiveAdd(r.Context(), req.Ref, req.Download)
	if err != nil {
		writeError(w, archiveErrStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"resource": res, "status": status})
}

func (s *Server) handleArchiveSuggestions(w http.ResponseWriter, r *http.Request, a *app.App) {
	type view struct {
		library.ArchiveSuggestion
		SourceURL string `json:"sourceUrl"`
	}
	list := a.ArchiveSuggestions()
	out := make([]view, 0, len(list))
	for _, sg := range list {
		out = append(out, view{sg, "https://archive.org/details/" + url.PathEscape(sg.Identifier)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"suggestions": out})
}

func (s *Server) handleArchiveDecision(w http.ResponseWriter, r *http.Request, a *app.App) {
	var accept bool
	switch r.PathValue("decision") {
	case "accept":
		accept = true
	case "dismiss":
	default:
		writeError(w, http.StatusNotFound, "unknown decision")
		return
	}
	status, err := a.ArchiveResolveSuggestion(r.Context(), r.PathValue("id"), accept)
	if err != nil {
		writeError(w, archiveErrStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": status})
}

// handleIntSuggest lets a paired program (the browser extension) suggest an
// archive.org item. The operator accepts or dismisses it in Arcana.
func (s *Server) handleIntSuggest(w http.ResponseWriter, r *http.Request, a *app.App) {
	var req struct {
		Ref   string `json:"ref"`
		Title string `json:"title"`
	}
	if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Ref) == "" {
		writeError(w, http.StatusBadRequest, "give an archive.org link or identifier in \"ref\"")
		return
	}
	c, _ := r.Context().Value(clientKey).(integration.Client)
	sg, err := a.ArchiveSuggest(req.Ref, req.Title, c.Name)
	if err != nil {
		st := http.StatusBadRequest
		if errors.Is(err, library.ErrReadOnly) {
			st = http.StatusConflict
		}
		writeError(w, st, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"suggestion": sg,
		"message": "Suggested. Accept it in Arcana (Discover → Internet Archive) to add and download it."})
}
