package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"example.com/service-pilot/s10/internal/catalog"
)

// apiError is the standard JSON error body.
type apiError struct {
	Error          string `json:"error"`
	Code           string `json:"code,omitempty"`
	CurrentVersion int64  `json:"current_version,omitempty"`
	Details        any    `json:"details,omitempty"`
}

// NewHandler builds the HTTP handler for the configurator API. The server
// depends only on the Go standard library.
func NewHandler(svc *Service) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})

	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			writeJSON(w, http.StatusNotFound, apiError{Error: "not found", Code: "not_found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"service": "desk-configurator",
			"endpoints": []string{
				"GET  /api/v1/catalog?version=N",
				"POST /api/v1/catalog/batch",
				"PUT  /api/v1/sessions/{id}/selection",
				"GET  /api/v1/sessions/{id}",
				"POST /api/v1/query",
				"GET  /api/v1/availability?session_id=...&known_version=N",
				"GET  /api/v1/cache/stats",
				"GET  /healthz",
			},
		})
	})

	mux.HandleFunc("GET /api/v1/catalog", func(w http.ResponseWriter, r *http.Request) {
		var cat *catalog.Catalog
		if v := r.URL.Query().Get("version"); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, apiError{Error: "version must be an integer", Code: "bad_request"})
				return
			}
			c, ok := svc.Store.Version(n)
			if !ok {
				writeJSON(w, http.StatusNotFound, apiError{Error: "catalog version not found", Code: "unknown_version"})
				return
			}
			cat = c
		} else {
			cat = svc.Store.Current()
		}
		writeJSON(w, http.StatusOK, cat)
	})

	mux.HandleFunc("POST /api/v1/catalog/batch", func(w http.ResponseWriter, r *http.Request) {
		var req catalog.BatchRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "invalid JSON body: " + err.Error(), Code: "bad_request"})
			return
		}
		next, err := svc.Store.ApplyBatch(req)
		if err != nil {
			var be *catalog.BatchError
			if errors.As(err, &be) {
				writeJSON(w, http.StatusBadRequest, apiError{
					Error:   "batch rejected; previous catalog version remains active",
					Code:    "invalid_batch",
					Details: be.Issues,
				})
				return
			}
			var vc *catalog.VersionConflictError
			if errors.As(err, &vc) {
				writeJSON(w, http.StatusConflict, apiError{
					Error:          vc.Error(),
					Code:           "version_conflict",
					CurrentVersion: vc.Current,
				})
				return
			}
			writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error(), Code: "internal"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": next.Version})
	})

	mux.HandleFunc("PUT /api/v1/sessions/{id}/selection", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var body struct {
			ComponentID string    `json:"component_id"`
			Selection   Selection `json:"selection"`
		}
		if err := decodeJSON(w, r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "invalid JSON body: " + err.Error(), Code: "bad_request"})
			return
		}
		if body.Selection == nil {
			body.Selection = Selection{}
		}
		if err := ValidateSelection(svc.Store.Current(), body.Selection); err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error(), Code: "invalid_selection"})
			return
		}
		sess := svc.Sessions.Save(id, body.ComponentID, body.Selection)
		writeJSON(w, http.StatusOK, sess)
	})

	mux.HandleFunc("GET /api/v1/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		sess, ok := svc.Sessions.Get(id)
		if !ok {
			writeJSON(w, http.StatusNotFound, apiError{Error: "session not found", Code: "session_not_found"})
			return
		}
		writeJSON(w, http.StatusOK, sess)
	})

	mux.HandleFunc("POST /api/v1/query", func(w http.ResponseWriter, r *http.Request) {
		var req QueryRequest
		if r.Body != nil {
			if err := decodeJSON(w, r, &req); err != nil {
				writeJSON(w, http.StatusBadRequest, apiError{Error: "invalid JSON body: " + err.Error(), Code: "bad_request"})
				return
			}
		}
		req.IncludeStats = true // HTTP callers get the cache/solve accounting
		respondQuery(w, r, svc, req)
	})

	mux.HandleFunc("GET /api/v1/availability", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		req := QueryRequest{
			SessionID:    q.Get("session_id"),
			ComponentID:  q.Get("component_id"),
			IncludeStats: true,
		}
		if v := q.Get("known_version"); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, apiError{Error: "known_version must be an integer", Code: "bad_request"})
				return
			}
			req.KnownVersion = n
		}
		if v := q.Get("catalog_version"); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, apiError{Error: "catalog_version must be an integer", Code: "bad_request"})
				return
			}
			req.CatalogVersion = n
		}
		respondQuery(w, r, svc, req)
	})

	mux.HandleFunc("GET /api/v1/cache/stats", func(w http.ResponseWriter, r *http.Request) {
		hits, misses := svc.Cache.Counters()
		writeJSON(w, http.StatusOK, map[string]any{
			"entries": svc.Cache.Len(),
			"hits":    hits,
			"misses":  misses,
		})
	})

	return mux
}

func respondQuery(w http.ResponseWriter, r *http.Request, svc *Service, req QueryRequest) {
	res, err := svc.Query(r.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidSelection):
			writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error(), Code: "invalid_selection"})
		case errors.Is(err, ErrUnknownCatalogVersion), errors.Is(err, ErrUnknownComponent):
			writeJSON(w, http.StatusNotFound, apiError{Error: err.Error(), Code: "not_found"})
		default:
			writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error(), Code: "internal"})
		}
		return
	}
	if res.Status == StatusVersionChanged {
		writeJSON(w, http.StatusConflict, res)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}
