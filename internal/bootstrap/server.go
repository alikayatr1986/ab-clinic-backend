package bootstrap

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"medcation.care/backend/internal/publicapi"
)

func Run(command string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if os.Getenv("MEDCATION_LOCAL_INGRESS") == "1" {
		return runIngress(ctx, command)
	}
	c, err := loadConfig(command, os.Environ)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", c.address)
	if err != nil {
		return errors.New("cannot bind runtime listener")
	}
	client := &http.Client{
		Timeout: 2 * time.Second,
		CheckRedirect: func(
			*http.Request,
			[]*http.Request,
		) error {
			return http.ErrUseLastResponse
		},
	}
	defer client.CloseIdleConnections()
	router := newRouter(client, c.dependency)
	if command == "bff" && os.Getenv("MEDCATION_BFF_MODE") == "ordinary" && os.Getenv("MEDCATION_FIXTURE") == "1" {
		fixture, err := publicapi.New()
		if err != nil {
			listener.Close()
			return errors.New("invalid fixture contract")
		}
		router.Get("/api/v1/fixture", fixture.ServeHTTP)
	}
	return serve(ctx, listener, router, c.drain)
}

func newRouter(client *http.Client, dependency string) *chi.Mux {
	router := chi.NewRouter()
	router.Get("/livez", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	router.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, dependency, nil)
		if err == nil {
			resp, err := client.Do(req)
			if err == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					w.WriteHeader(http.StatusOK)
					return
				}
			}
		}
		http.Error(w, "not ready", http.StatusServiceUnavailable)
	})
	return router
}

func serve(ctx context.Context, listener net.Listener, handler http.Handler, drain time.Duration) error {
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	result := make(chan error, 1)
	go func() { result <- server.Serve(listener) }()
	select {
	case <-result:
		return errors.New("runtime listener stopped unexpectedly")
	case <-ctx.Done():
		// Stop admission without cancelling active request contexts.
		deadline, cancel := context.WithTimeout(context.Background(), drain)
		defer cancel()
		if err := server.Shutdown(deadline); err != nil {
			server.Close()
			return err
		}
		return nil
	}
}
