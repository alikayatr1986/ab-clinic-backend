package foundation

import (
	"github.com/go-chi/chi/v5"
	"net/http"
	"strconv"
)

// Handler requires a trusted caller resolver. The synthetic routes are mounted only by the proof.
func Handler(service *Service, resolve func(*http.Request) Caller) http.Handler {
	router := chi.NewRouter()
	handle := func(op Operation) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 32)
			if err != nil || id <= 0 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			payload, err := service.Access(r.Context(), resolve(r), int32(id), op)
			switch err {
			case ErrDenied:
				w.WriteHeader(http.StatusForbidden)
			case nil:
				if op == Advance {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				_, _ = w.Write([]byte(payload))
			default:
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		}
	}
	router.Get("/resources/{id}", handle(Read))
	router.Post("/resources/{id}/advance", handle(Advance))
	return router
}
