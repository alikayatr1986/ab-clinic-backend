package bootstrap

import (
	"crypto/subtle"
	"encoding/json"
	"github.com/jackc/pgx/v5/pgxpool"
	"medcation.care/backend/internal/doctorapi"
	"medcation.care/backend/internal/modules/foundation"
	"net/http"
)

type workspaceReader struct{ service *foundation.Service }

func (s workspaceReader) ReadWorkspace(w http.ResponseWriter, r *http.Request, p doctorapi.ReadWorkspaceParams) {
	if p.Workspace < 1 || p.Resource < 1 {
		w.WriteHeader(400)
		return
	}
	// The service credential identifies the single fixture adapter. Never trust an actor header.
	caller := foundation.Caller{Actor: 1, Workspace: p.Workspace, Purpose: "fixture-care"}
	label, err := s.service.Access(r.Context(), caller, p.Resource, foundation.Read)
	if err == foundation.ErrDenied {
		w.WriteHeader(403)
		return
	}
	if err != nil {
		w.WriteHeader(503)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(doctorapi.ReadWorkspace200JSONResponse{Label: label})
}

func protectedCore(pool *pgxpool.Pool, key []byte) http.HandlerFunc {
	handler := doctorapi.Handler(workspaceReader{foundation.NewService(pool)})
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+string(key))) != 1 {
			w.WriteHeader(403)
			return
		}
		handler.ServeHTTP(w, r)
	}
}

func workspaceProxy(client *http.Client, key []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if len(q) != 2 || len(q["workspace"]) != 1 || len(q["resource"]) != 1 {
			w.WriteHeader(400)
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), "GET", "http://core:8080/api/v1/workspace", nil)
		if err != nil {
			w.WriteHeader(400)
			return
		}
		req.URL.RawQuery = q.Encode()
		req.Header.Set("Authorization", "Bearer "+string(key))
		res, err := client.Do(req)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			w.WriteHeader(res.StatusCode)
			return
		}
		var result doctorapi.ReadWorkspace200JSONResponse
		if json.NewDecoder(res.Body).Decode(&result) != nil {
			w.WriteHeader(503)
			return
		}
		json.NewEncoder(w).Encode(result)
	}
}
