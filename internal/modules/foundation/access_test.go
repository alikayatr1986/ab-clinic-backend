//go:build integration

package foundation_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"medcation.care/backend/internal/modules/foundation"
)

func checkAuthorization(t *testing.T, owner, api, worker *pgxpool.Pool) {
	ctx := t.Context()
	exec := func(sql string) {
		t.Helper()
		if _, err := owner.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO foundation.affiliations VALUES
 (7,1,'practitioner',true,true,now()+interval '1 hour'),
 (7,2,'practitioner',true,true,now()+interval '1 hour'),
 (8,1,'practitioner',true,true,now()+interval '1 hour');
 INSERT INTO foundation.resources(id,workspace,practitioner,payload)
 VALUES(11,1,7,'alpha'),(22,2,7,'beta'),(33,1,8,'gamma')`)
	scalar := func(db *pgxpool.Pool, sql string) int {
		t.Helper()
		var n int
		if err := db.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	pid := scalar(api, "SELECT pg_backend_pid()")
	service := foundation.NewService(api)
	request := func(c foundation.Caller, path string, want int, body string) {
		t.Helper()
		server := httptest.NewServer(foundation.Handler(service, func(*http.Request) foundation.Caller { return c }))
		defer server.Close()
		method := "GET"
		if strings.HasSuffix(path, "/advance") {
			method = "POST"
		}
		req, err := http.NewRequestWithContext(ctx, method, server.URL+"/resources/"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Workspace", "2")
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want || string(data) != body {
			t.Fatalf("%s %s status %d, bytes %d, expected %d: %v", method, path, res.StatusCode, len(data), want, err)
		}
		t.Log(method, path, "workspace", c.Workspace, "status", want, "bytes", len(data))
	}
	a := foundation.Caller{Actor: 7, Workspace: 1, Purpose: "fixture-care"}
	b := a
	b.Workspace = 2
	request(a, "11", 200, "alpha")
	request(a, "22", 403, "")
	request(a, "22/advance", 403, "")
	request(b, "22", 200, "beta")
	request(b, "11", 403, "")
	request(a, "33", 403, "")
	request(a, "11/advance", 204, "")
	if scalar(owner, "SELECT count(*) FROM audit.events WHERE outcome='authorized' AND revision=1") != 2 ||
		scalar(owner, "SELECT count(*) FROM audit.events WHERE outcome='changed' AND revision=2") != 1 ||
		scalar(owner, "SELECT count(*) FROM audit.events WHERE outcome='denied'") != 4 {
		t.Fatal("missing evidence")
	}
	clean := func() {
		t.Helper()
		if scalar(api, "SELECT pg_backend_pid()") != pid || scalar(api, "SELECT count(*) FROM foundation.resources") != 0 ||
			scalar(api, `SELECT count(*) FROM unnest(ARRAY['app.actor','app.workspace','app.purpose']) k WHERE nullif(current_setting(k,true),'') IS NOT NULL`) != 0 {
			t.Fatal("connection context leaked or connection changed")
		}
	}
	clean()
	for _, workspace := range []string{"1", "2"} {
		err := pgx.BeginFunc(ctx, api, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `SELECT set_config('app.actor','7',true),set_config('app.workspace',$1,true),set_config('app.purpose','fixture-care',true)`, workspace)
			if err != nil {
				return err
			}
			var id, count int
			if err := tx.QueryRow(ctx, "SELECT min(id), count(*) FROM foundation.resources").Scan(&id, &count); err != nil {
				return err
			}
			if count != 1 || workspace == "1" && id != 11 || workspace == "2" && id != 22 {
				t.Fatal("cross-scope SQL read")
			}
			tag, err := tx.Exec(ctx, "UPDATE foundation.resources SET revision=revision+1 WHERE id<>$1", id)
			if tag.RowsAffected() != 0 {
				t.Fatal("cross-scope SQL update")
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		clean()
		t.Log("restricted SQL workspace", workspace, "isolated and same session clean")
	}
	missing := a
	missing.Actor = 99
	request(missing, "11", 403, "")
	missing = a
	missing.Purpose = ""
	request(missing, "11", 403, "")
	for _, change := range []string{
		"role_name='admin'",
		"role_name='practitioner', eligible=false",
		"eligible=true, expires_at=now()",
		"expires_at=now()+interval '1 hour', active=false",
	} {
		t.Log("deny after policy change:", change)
		exec("UPDATE foundation.affiliations SET " + change + " WHERE workspace=1 AND actor=7")
		request(a, "11", 403, "")
		request(a, "11/advance", 403, "")
	}
	request(b, "22", 200, "beta")
	clean()
	for _, db := range []*pgxpool.Pool{api, worker} {
		for _, sql := range []string{"UPDATE audit.events SET purpose='other'", "DELETE FROM audit.events", "TRUNCATE audit.events", "SELECT * FROM audit.events"} {
			_, err := db.Exec(ctx, sql)
			var e *pgconn.PgError
			if !errors.As(err, &e) || e.Code != "42501" {
				t.Fatal(sql, err)
			}
		}
	}
	t.Log("API and worker denied UPDATE DELETE TRUNCATE SELECT, SQLSTATE 42501")
	exec("ALTER TABLE audit.events ADD CONSTRAINT inject_failure CHECK(outcome IN ('denied','failed')) NOT VALID")
	request(b, "22", 503, "")
	request(b, "22/advance", 503, "")
	if scalar(owner, "SELECT revision FROM foundation.resources WHERE id=22") != 1 ||
		scalar(owner, "SELECT count(*) FROM audit.events WHERE outcome='failed'") != 2 {
		t.Fatal("rollback or failure evidence missing")
	}
	clean()
	t.Log("audit failure: protected bytes 0, revision remains 1, durable failure events 2")
}
