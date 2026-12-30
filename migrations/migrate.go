package migrations

import (
	"context"
	"embed"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

//go:embed *.sql
var chain embed.FS

func Up(ctx context.Context, dsn string) (int, error) {
	if dsn == "" {
		return 0, errors.New("missing migrator connection string")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || cfg.Database != "medcation_core" || cfg.User != "core_migrator" {
		return 0, errors.New("invalid core migrator configuration")
	}
	cfg.RuntimeParams["role"] = "core_owner"
	cfg.RuntimeParams["search_path"] = "public"
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	db.SetMaxOpenConns(1)
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockTimeout(1, 30))
	if err != nil {
		return 0, err
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, chain, goose.WithSessionLocker(locker))
	if err != nil {
		return 0, err
	}
	results, err := provider.Up(ctx)
	return len(results), err
}
