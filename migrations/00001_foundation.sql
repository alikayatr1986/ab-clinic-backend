-- +goose Up
CREATE SCHEMA foundation;
CREATE TABLE foundation.probes (
    id integer PRIMARY KEY,
    label text NOT NULL
);
INSERT INTO foundation.probes (id, label) VALUES (1, 'ready');
GRANT USAGE ON SCHEMA foundation TO core_api, core_worker;
GRANT SELECT ON foundation.probes TO core_api, core_worker;
