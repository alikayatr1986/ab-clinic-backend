-- name: ProbeLabel :one
SELECT label FROM foundation.probes WHERE id = $1;
