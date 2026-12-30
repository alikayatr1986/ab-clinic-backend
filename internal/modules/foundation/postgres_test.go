//go:build integration

package foundation_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"medcation.care/backend/internal/modules/foundation/internal/foundationdb"
)

func password() string {
	b := make([]byte, 24)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func TestPostgres(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	binary := filepath.Join(t.TempDir(), "migrate")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.Command("go", "build", "-o", binary, "./cmd/migrate")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	project := "f04-" + password()[:12]
	creds := map[string]string{"core_api": password(), "core_worker": password(), "keycloak_app": password(), "core_migrator": password()}
	env := append(os.Environ(), "POSTGRES_PASSWORD="+password(), "MIGRATOR_PASSWORD="+creds["core_migrator"], "KEYCLOAK_PASSWORD="+creds["keycloak_app"], "WORKER_PASSWORD="+creds["core_worker"], "API_PASSWORD="+creds["core_api"])
	compose := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("docker", append([]string{"compose", "-p", project, "-f", "../../../../deployments/compose/postgres.yml"}, args...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	defer compose("down", "-v")
	compose("up", "-d", "--wait", "--wait-timeout", "60")
	address := compose("port", "postgres", "5432")
	dsn := func(role, db string) string {
		return fmt.Sprintf("postgres://%s:%s@%s/%s?sslmode=disable", role, creds[role], address, db)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	migrate := func() *exec.Cmd {
		cmd := exec.CommandContext(ctx, binary)
		cmd.Env = append(os.Environ(), "MEDCATION_MIGRATOR_URL="+dsn("core_migrator", "medcation_core"))
		return cmd
	}
	results := make(chan string, 2)
	for range 2 {
		go func() {
			out, err := migrate().CombinedOutput()
			if err != nil {
				results <- err.Error() + string(out)
				return
			}
			results <- strings.TrimSpace(string(out))
		}()
	}
	counts := map[string]int{}
	for range 2 {
		result := <-results
		t.Log("concurrent:", result)
		counts[result]++
	}
	files, err := filepath.Glob(filepath.Join(root, "migrations", "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatal("expected an ordered SQL migration chain", err)
	}
	fullRun := fmt.Sprintf("applied %d migrations", len(files))
	if counts[fullRun] != 1 || counts["applied 0 migrations"] != 1 {
		t.Fatal(counts)
	}
	out, err := migrate().CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "applied 0 migrations" {
		t.Fatal(err, string(out))
	}
	t.Log("rerun:", string(out))
	pool := func(role, db string) *pgxpool.Pool {
		config, err := pgxpool.ParseConfig(dsn(role, db))
		if err != nil {
			t.Fatal("invalid pool configuration")
		}
		config.MaxConns = 1
		if role == "core_migrator" {
			config.ConnConfig.RuntimeParams["role"] = "core_owner"
		}
		p, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatal("pool initialization failed")
		}
		t.Cleanup(p.Close)
		return p
	}
	denied := func(action string, err error) {
		t.Helper()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("%s: expected insufficient_privilege, got %v", action, err)
		}
		t.Log(action, "denied", pgErr.Code)
	}
	if err := pool("keycloak_app", "keycloak_db").Ping(ctx); err != nil {
		t.Fatal(err)
	}
	denied("Keycloak to core", pool("keycloak_app", "medcation_core").Ping(ctx))
	for _, role := range []string{"core_api", "core_worker"} {
		db := pool(role, "medcation_core")
		label, err := foundationdb.New(db).ProbeLabel(ctx, 1)
		if err != nil || label != "ready" {
			t.Fatal(role, err)
		}
		t.Log(role, "sqlc read:", label)
		for _, sql := range []string{"CREATE SCHEMA forbidden", "CREATE TABLE public.forbidden(id int)", "CREATE TABLE foundation.forbidden(id int)", "CREATE TEMP TABLE forbidden(id int)", "ALTER TABLE foundation.probes ADD COLUMN forbidden int", "DROP TABLE foundation.probes", "SET ROLE core_owner"} {
			_, err := db.Exec(ctx, sql)
			denied(role+" "+sql, err)
		}
		denied(role+" to Keycloak", pool(role, "keycloak_db").Ping(ctx))
	}
	t.Run("authorization", func(t *testing.T) {
		checkAuthorization(t, pool("core_migrator", "medcation_core"), pool("core_api", "medcation_core"), pool("core_worker", "medcation_core"))
	})
}
