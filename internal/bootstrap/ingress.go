package bootstrap

import (
	"context"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"medcation.care/backend/internal/sessions"
)

// The local Compose proof uses service DNS and fixed internal ports.
// Normal standalone processes retain their loopback-only configuration.
func runIngress(ctx context.Context, command string) error {
	router := chi.NewRouter()
	switch command {
	case "api":
		pool, err := pgxpool.New(ctx, "host=postgres dbname=medcation_core user=core_api sslmode=disable pool_max_conns=2")
		if err != nil {
			return errors.New("invalid local pool")
		}
		defer pool.Close()
		for _, mode := range []string{"ordinary", "privileged"} {
			key, err := os.ReadFile("/run/secrets/" + mode)
			if err != nil || len(key) < 32 {
				return errors.New("missing local service credential")
			}
			if mode == "ordinary" {
				router.Get("/api/v1/workspace", protectedCore(pool, key))
			}
			router.Get("/probe/"+mode, func(w http.ResponseWriter, r *http.Request) {
				if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+string(key))) != 1 {
					w.WriteHeader(403)
					return
				}
				deadline, cancel := context.WithTimeout(r.Context(), 2*time.Second)
				defer cancel()
				if pool.Ping(deadline) != nil {
					w.WriteHeader(503)
					return
				}
				w.Header().Set("Content-Type", "text/plain")
				_, _ = w.Write([]byte(mode))
			})
		}
	case "bff":
		mode := os.Getenv("MEDCATION_BFF_MODE")
		mountPath, probe := "/run/secrets/ordinary", "http://core:8080/probe/ordinary"
		if mode == "privileged" {
			mountPath, probe = "/run/secrets/privileged", "http://core:8080/probe/privileged"
		} else if mode != "ordinary" {
			return errors.New("invalid local BFF mode")
		}
		key, err := os.ReadFile(mountPath)
		if err != nil || len(key) < 32 {
			return errors.New("missing local BFF credential")
		}
		client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		defer client.CloseIdleConnections()
		handler, closeSessions, err := sessions.New(mode, workspaceProxy(client, key))
		if err != nil {
			return err
		}
		defer closeSessions()
		router.Handle("/api/*", handler)
		router.Get("/api/ingress", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			req, err := http.NewRequestWithContext(r.Context(), "GET", probe, nil)
			if err != nil {
				w.WriteHeader(503)
				return
			}
			req.Header.Set("Authorization", "Bearer "+string(key))
			resp, err := client.Do(req)
			if err != nil {
				w.WriteHeader(503)
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				w.WriteHeader(503)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(mode))
		})
	default:
		return errors.New("unknown local runtime")
	}
	listener, err := net.Listen("tcp", ":8080")
	if err != nil {
		return err
	}
	return serve(ctx, listener, router, 10*time.Second)
}
