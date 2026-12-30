-- +goose Up
CREATE TABLE foundation.affiliations (
    actor integer NOT NULL,
    workspace integer NOT NULL,
    role_name text NOT NULL,
    eligible boolean NOT NULL,
    active boolean NOT NULL,
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (actor, workspace)
);

CREATE TABLE foundation.resources (
    id integer PRIMARY KEY,
    workspace integer NOT NULL,
    practitioner integer NOT NULL,
    payload text NOT NULL,
    revision integer NOT NULL DEFAULT 1
);

-- Lock the relevant facts until the decision and its effects commit.
-- +goose StatementBegin
CREATE FUNCTION foundation.current_facts()
RETURNS TABLE (role_name text, eligible boolean, active boolean, unexpired boolean)
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog AS $$
    SELECT a.role_name, a.eligible, a.active, a.expires_at > clock_timestamp()
    FROM foundation.affiliations a
    WHERE a.actor = NULLIF(current_setting('app.actor', true), '')::integer
      AND a.workspace = NULLIF(current_setting('app.workspace', true), '')::integer
    FOR SHARE
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION foundation.current_facts() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION foundation.current_facts() TO core_api;

ALTER TABLE foundation.resources ENABLE ROW LEVEL SECURITY;
ALTER TABLE foundation.resources FORCE ROW LEVEL SECURITY;
CREATE POLICY provision ON foundation.resources TO core_owner USING (true) WITH CHECK (true);
CREATE POLICY assigned ON foundation.resources TO core_api USING (
    workspace = NULLIF(current_setting('app.workspace', true), '')::integer
    AND practitioner = NULLIF(current_setting('app.actor', true), '')::integer
    AND current_setting('app.purpose', true) = 'fixture-care'
    AND EXISTS (SELECT 1 FROM foundation.current_facts()
                WHERE role_name = 'practitioner' AND eligible AND active AND unexpired)
);
GRANT SELECT, UPDATE (revision) ON foundation.resources TO core_api;

CREATE SCHEMA audit;
CREATE TABLE audit.events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    actor integer NOT NULL,
    workspace integer NOT NULL,
    resource integer NOT NULL,
    revision integer,
    purpose text NOT NULL,
    operation text NOT NULL CHECK (operation IN ('read','advance')),
    outcome text NOT NULL CHECK (outcome IN ('authorized','changed','denied','failed')),
    policy_version integer NOT NULL
);
GRANT USAGE ON SCHEMA audit TO core_api;
GRANT INSERT (actor,workspace,resource,revision,purpose,operation,outcome,policy_version)
    ON audit.events TO core_api;
