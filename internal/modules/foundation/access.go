package foundation

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Caller struct {
	Actor, Workspace int32
	Purpose          string
}

type Operation string

const (
	Read    Operation = "read"
	Advance Operation = "advance"
)

type outcome string

const (
	authorized outcome = "authorized"
	changed    outcome = "changed"
	denied     outcome = "denied"
	failed     outcome = "failed"
)

var ErrDenied = errors.New("access denied")
var ErrUnavailable = errors.New("operation unavailable")

type Service struct{ pool *pgxpool.Pool }

func NewService(pool *pgxpool.Pool) *Service { return &Service{pool: pool} }

type facts struct {
	role                        string
	eligible, active, unexpired bool
}

func (f facts) permits(c Caller, op Operation) bool {
	return (op == Read || op == Advance) && c.Actor > 0 && c.Workspace > 0 && c.Purpose == "fixture-care" &&
		f.role == "practitioner" && f.active && f.eligible && f.unexpired
}

type evidence struct {
	caller    Caller
	resource  int32
	operation Operation
}

func (e evidence) append(ctx context.Context, tx pgx.Tx, result outcome, revision *int32) error {
	purpose := "unspecified"
	if e.caller.Purpose == "fixture-care" {
		purpose = e.caller.Purpose
	}
	tag, err := tx.Exec(ctx, `INSERT INTO audit.events
 (actor,workspace,resource,revision,purpose,operation,outcome,policy_version)
 VALUES ($1,$2,$3,$4,$5,$6,$7,1)`, e.caller.Actor, e.caller.Workspace, e.resource, revision, purpose, e.operation, result)
	if err != nil || tag.RowsAffected() != 1 {
		return ErrUnavailable
	}
	return nil
}

// Access accepts only identities resolved by the calling adapter.
func (s *Service) Access(ctx context.Context, c Caller, id int32, op Operation) (string, error) {
	event := evidence{c, id, op}
	var payload string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('app.actor',$1::integer::text,true),
 set_config('app.workspace',$2::integer::text,true),set_config('app.purpose',$3,true)`, c.Actor, c.Workspace, c.Purpose); err != nil {
			return err
		}
		var f facts
		err := tx.QueryRow(ctx, "SELECT role_name, eligible, active, unexpired FROM foundation.current_facts()").Scan(&f.role, &f.eligible, &f.active, &f.unexpired)
		if err != nil {
			return err
		}
		if !f.permits(c, op) {
			return ErrDenied
		}
		var revision int32
		var assigned, workspace int32
		err = tx.QueryRow(ctx, "SELECT practitioner, workspace, revision FROM foundation.resources WHERE id=$1", id).Scan(&assigned, &workspace, &revision)
		if err != nil {
			return err
		}
		if assigned != c.Actor || workspace != c.Workspace {
			return ErrDenied
		}
		result := authorized
		if op == Advance {
			result = changed
			err = tx.QueryRow(ctx, "UPDATE foundation.resources SET revision=revision+1 WHERE id=$1 RETURNING revision", id).Scan(&revision)
		} else {
			err = tx.QueryRow(ctx, "SELECT payload FROM foundation.resources WHERE id=$1 AND revision=$2", id, revision).Scan(&payload)
		}
		if err != nil {
			return err
		}
		return event.append(ctx, tx, result, &revision)
	})
	if err == nil {
		return payload, nil
	}

	// Release the first connection before persisting a denial or failure independently.
	status, reason := failed, ErrUnavailable
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, ErrDenied) {
		status, reason = denied, ErrDenied
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if pgx.BeginFunc(auditCtx, s.pool, func(tx pgx.Tx) error { return event.append(auditCtx, tx, status, nil) }) != nil {
		return "", ErrUnavailable
	}
	return "", reason
}
