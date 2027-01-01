-- name: Head :one
SELECT v.revision FROM csf_hive_refs r
JOIN hive_versions v ON v.repository = r.repository AND v.revision = r.target
WHERE r.repository = sqlc.arg(repository) AND r.name = sqlc.arg(ref_name) AND r.symbolic = '';

-- name: Fork :one
INSERT INTO csf_hive_refs (repository, name, target, symbolic)
SELECT v.repository, sqlc.arg(ref_name)::text, v.revision, '' FROM hive_versions v
WHERE v.repository = sqlc.arg(repository) AND v.revision = sqlc.arg(revision) AND hive_valid_ref(sqlc.arg(ref_name))
  AND hive_ref_available(v.repository, sqlc.arg(ref_name))
ON CONFLICT (repository, name) DO NOTHING
RETURNING target;

-- name: OpenWorker :one
WITH names AS (
    SELECT unnest(sqlc.arg(file_names)::text[]) AS name
), files AS (
    SELECT n.name, coalesce(e.content, ''::bytea) AS content,
           CASE WHEN e.kind IS NOT NULL THEN e.kind
                WHEN n.name = ANY(sqlc.arg(executables)::text[]) THEN 'executable'
                WHEN n.name = ANY(sqlc.arg(symlinks)::text[]) THEN 'symlink'
                ELSE 'regular' END AS kind
    FROM names n LEFT JOIN hive_files e
        ON e.repository = sqlc.arg(repository)::text AND e.revision = sqlc.arg(base_commit)::text
        AND e.name = n.name
    WHERE sqlc.arg(base_commit) = '' OR octet_length(e.content) <= sqlc.arg(max_file_size)::integer
), opened AS (
    INSERT INTO hive_workers (repository, base_commit, memory_start, memory_end, max_file_size)
    SELECT sqlc.arg(repository), sqlc.arg(base_commit), sqlc.arg(memory_start)::bigint,
           sqlc.arg(memory_end)::bigint, sqlc.arg(max_file_size)
    WHERE (SELECT count(*) FROM names) = (SELECT count(*) FROM files)
      AND NOT coalesce(sqlc.arg(executables)::text[] && sqlc.arg(symlinks)::text[], false)
      AND (sqlc.arg(base_commit) = '' OR EXISTS (
          SELECT FROM hive_versions WHERE repository = sqlc.arg(repository) AND revision = sqlc.arg(base_commit)
      ))
    RETURNING repository, worker
), mounted AS (
    INSERT INTO hive_working_entries (repository, worker, parent, name, kind, content)
    SELECT repository, worker, 'files', name, kind, content FROM opened CROSS JOIN files
)
SELECT worker FROM opened;

-- name: ListFiles :many
SELECT name, kind FROM hive_working_entries
WHERE repository = sqlc.arg(repository) AND worker = sqlc.arg(worker) AND parent = 'files'
ORDER BY name;

-- name: ReadMemory :one
SELECT content FROM hive_entries
WHERE repository = sqlc.arg(repository) AND revision = sqlc.arg(revision)
  AND parent = 'memory' AND kind = 'regular' AND name = lpad(to_hex(sqlc.arg(address)::bigint), 16, '0')
  AND sqlc.arg(address) >= 0 AND sqlc.arg(address) % 4096 = 0 AND octet_length(content) = 4096;

-- name: LockWorker :one
SELECT worker FROM hive_workers
WHERE repository = sqlc.arg(repository) AND worker = sqlc.arg(worker)
FOR UPDATE;

-- name: ClearMemory :exec
DELETE FROM hive_working_entries
WHERE repository = sqlc.arg(repository) AND worker = sqlc.arg(worker) AND parent = 'memory';

-- name: WriteMemory :one
INSERT INTO hive_working_entries (repository, worker, parent, name, content)
SELECT w.repository, w.worker, 'memory', lpad(to_hex(sqlc.arg(address)::bigint), 16, '0'), sqlc.arg(page)::bytea
FROM hive_workers w WHERE w.repository = sqlc.arg(repository) AND w.worker = sqlc.arg(worker)
  AND sqlc.arg(address) >= memory_start AND sqlc.arg(address) < memory_end
  AND sqlc.arg(address) % 4096 = 0 AND octet_length(sqlc.arg(page)::bytea) = 4096
ON CONFLICT (repository, worker, parent, name) DO UPDATE SET content = excluded.content
RETURNING name;

-- name: ReadVersionFile :one
SELECT content FROM hive_entries
WHERE repository = sqlc.arg(repository) AND revision = sqlc.arg(revision)
  AND parent = regexp_replace('files/' || sqlc.arg(name)::text, '/[^/]*$', '')
  AND name = split_part(sqlc.arg(name)::text, '/', -1);

-- name: ReadFile :one
SELECT substr(content, least(sqlc.arg(file_offset)::bigint, octet_length(content))::integer + 1,
              sqlc.arg(length)::integer)::bytea AS data
FROM hive_working_entries
WHERE repository = sqlc.arg(repository) AND worker = sqlc.arg(worker)
  AND parent = 'files' AND name = sqlc.arg(name) AND sqlc.arg(file_offset) >= 0 AND sqlc.arg(length) >= 0;

-- name: FileSize :one
SELECT octet_length(content)::bigint AS size FROM hive_working_entries
WHERE repository = sqlc.arg(repository) AND worker = sqlc.arg(worker)
  AND parent = 'files' AND name = sqlc.arg(name);

-- name: WriteFile :one
WITH bounds AS MATERIALIZED (
    SELECT w.repository, w.worker, sqlc.arg(file_offset)::bigint AS pos, sqlc.arg(data)::bytea AS data
    FROM hive_workers w
    WHERE w.repository = sqlc.arg(repository) AND w.worker = sqlc.arg(worker)
      AND sqlc.arg(file_offset)::bigint BETWEEN 0 AND w.max_file_size - octet_length(sqlc.arg(data)::bytea)
      AND octet_length(sqlc.arg(data)::bytea) > 0
)
UPDATE hive_working_entries e
SET content = CASE
    WHEN b.pos = 0 AND octet_length(b.data) >= octet_length(e.content) THEN b.data
    WHEN b.pos = octet_length(e.content) THEN e.content || b.data
    WHEN b.pos > octet_length(e.content) THEN
        e.content || decode(repeat('00', b.pos::integer - octet_length(e.content)), 'hex') || b.data
    ELSE overlay(e.content PLACING b.data FROM b.pos::integer + 1)
END
FROM bounds b
WHERE e.repository = b.repository AND e.worker = b.worker AND e.parent = 'files' AND e.name = sqlc.arg(name)
  AND (e.kind <> 'symlink' OR (b.pos = 0 AND e.content = ''::bytea))
RETURNING e.name;

-- name: TruncateFile :one
WITH bounds AS MATERIALIZED (
    SELECT w.repository, w.worker, sqlc.arg(size)::bigint AS size FROM hive_workers w
    WHERE w.repository = sqlc.arg(repository) AND w.worker = sqlc.arg(worker)
      AND sqlc.arg(size)::bigint BETWEEN 0 AND w.max_file_size
)
UPDATE hive_working_entries e
SET content = CASE
    WHEN b.size <= octet_length(e.content) THEN substr(e.content, 1, b.size::integer)
    ELSE e.content || decode(repeat('00', b.size::integer - octet_length(e.content)), 'hex')
END
FROM bounds b
WHERE e.repository = b.repository AND e.worker = b.worker AND e.parent = 'files' AND e.name = sqlc.arg(name)
  AND e.kind <> 'symlink'
RETURNING e.name;

-- name: CloseWorker :exec
DELETE FROM hive_workers WHERE repository = sqlc.arg(repository) AND worker = sqlc.arg(worker);
