package bootstrap

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestConfig(t *testing.T) {
	for _, mode := range []string{"api", "ordinary", "privileged"} {
		t.Run(mode, func(t *testing.T) {
			command, prefix := "api", "MEDCATION_API_"
			if mode != "api" {
				command = "bff"
				prefix = "MEDCATION_BFF_ORDINARY_"
			}
			if mode == "privileged" {
				prefix = "MEDCATION_BFF_PRIVILEGED_"
			}
			env := []string{"MEDCATION_BFF_MODE=" + mode, prefix + "LISTEN=127.0.0.1:8080", prefix + "DEPENDENCY_URL=http://127.0.0.1:8090/readyz", prefix + "DRAIN=1s"}
			read := func() []string { return env }
			c, err := loadConfig(command, read)
			if err != nil || c.drain != time.Second {
				t.Fatal(c, err)
			}
			for i, bad := range []string{"MEDCATION_BFF_MODE=invalid", prefix + "LISTEN=0.0.0.0:80", prefix + "DEPENDENCY_URL=http://secret@127.0.0.1:81", prefix + "DRAIN=0s"} {
				if i == 0 && mode == "api" {
					continue
				}
				orig := env[i]
				env[i] = bad
				if _, err := loadConfig(command, read); err == nil {
					t.Errorf("accepted invalid field %d", i)
				}
				env[i] = orig
			}
			env = env[:2]
			if _, err := loadConfig(command, read); err == nil {
				t.Fatal("missing dependency address accepted")
			}
		})
	}
}

func TestSelfProbe(t *testing.T) {
	_, err := loadConfig("api", func() []string {
		return []string{
			"MEDCATION_API_LISTEN=127.0.0.1:8080",
			"MEDCATION_API_DEPENDENCY_URL=http://[::ffff:127.0.0.1]:8080/livez",
		}
	})
	if err == nil {
		t.Fatal("accepted a self probe")
	}
}

func TestReadiness(t *testing.T) {
	dep := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer dep.Close()
	app := httptest.NewServer(newRouter(dep.Client(), dep.URL))
	defer app.Close()
	check := func(path string, status int) {
		res, err := app.Client().Get(app.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status || (status == 503 && string(body) != "not ready\n") {
			t.Fatal(res.StatusCode, string(body), err)
		}
	}
	check("/readyz", 200)
	dep.Close()
	check("/readyz", 503)
	check("/livez", 200)
}

type observedListener struct {
	net.Listener
	closed chan struct{}
}

func (l *observedListener) Close() error {
	err := l.Listener.Close()
	close(l.closed)
	return err
}

func TestDrain(t *testing.T) {
	for _, test := range []struct {
		name   string
		window time.Duration
		expire bool
	}{{"complete", 2 * time.Second, false}, {"deadline", 100 * time.Millisecond, true}} {
		t.Run(test.name, func(t *testing.T) {
			entered, release, cancelled := make(chan struct{}), make(chan struct{}), make(chan struct{})
			dep := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				select {
				case <-release:
					w.WriteHeader(200)
				case <-r.Context().Done():
					close(cancelled)
				}
			}))
			defer dep.Close()
			defer closeIfOpen(release)
			raw, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			listener := &observedListener{raw, make(chan struct{})}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			done := make(chan error, 1)
			go func() { done <- serve(ctx, listener, newRouter(dep.Client(), dep.URL), test.window) }()
			result := make(chan int, 1)
			go func() {
				client := http.Client{Timeout: 4 * time.Second}
				res, err := client.Get("http://" + raw.Addr().String() + "/readyz")
				if err != nil {
					result <- 0
					return
				}
				res.Body.Close()
				result <- res.StatusCode
			}()
			wait(t, entered)
			stop()
			wait(t, listener.closed)
			if !test.expire {
				close(release)
			}
			select {
			case err := <-done:
				if test.expire {
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatal(err)
					}
					wait(t, cancelled)
				} else if err != nil || <-result != 200 {
					t.Fatal("admitted request failed", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("shutdown exceeded bound")
			}
		})
	}
}

func closeIfOpen(ch chan struct{}) {
	select {
	case <-ch:
	default:
		close(ch)
	}
}
func wait(t *testing.T, ch chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout")
	}
}
