-- Apply after the Hive object, reference and tree index tables.
CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE FUNCTION hive_object_id(kind text, data bytea) RETURNS text
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
    SELECT encode(digest(convert_to(kind || ' ' || octet_length(data), 'UTF8')
                         || '\x00'::bytea || data, 'sha1'), 'hex')
$$;

-- A lookup is pinned to a commit, even if a branch advances concurrently.
CREATE VIEW hive_versions AS
SELECT c.repository, c.hash AS revision, t.hash AS tree
FROM csf_hive_objects c
CROSS JOIN LATERAL (
    SELECT * FROM csf_hive_objects
    WHERE repository = c.repository AND hash = encode(substr(c.content, 6, 40), 'escape')
    LIMIT 1
) t
WHERE c.type = 'commit' AND substr(c.content, 1, 5) = 'tree '::bytea
  AND substr(c.content, 46, 1) = '\x0a'::bytea
  AND t.type = 'tree' AND c.size = octet_length(c.content) AND t.size = octet_length(t.content)
  AND c.hash = hive_object_id(c.type, c.content)
  AND t.hash = hive_object_id(t.type, t.content);

-- Look up each object by its full key before checking its contents. The
-- planner can otherwise hash every blob for every path in a new repository
-- before PostgreSQL has collected statistics for it.
CREATE VIEW hive_entries AS
SELECT v.repository, v.revision, p.parent, p.name, p.kind, o.content
FROM hive_versions v
JOIN csf_hive_tree_paths p USING (repository, tree)
CROSS JOIN LATERAL (
    SELECT * FROM csf_hive_objects
    WHERE repository = p.repository AND hash = p.blob
    LIMIT 1
) o
WHERE o.type = 'blob' AND p.size = o.size
  AND o.size = octet_length(o.content) AND o.hash = hive_object_id('blob', o.content);

CREATE VIEW hive_files AS
SELECT repository, revision, substr(parent || '/' || name, 7)::text AS name, kind, content
FROM hive_entries WHERE parent = 'files' OR starts_with(parent, 'files/');

CREATE FUNCTION hive_valid_path(path text) RETURNS boolean
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
    SELECT octet_length(path) BETWEEN 1 AND 4095 AND NOT EXISTS (
        SELECT FROM unnest(string_to_array(path, '/')) AS part
        WHERE octet_length(part) NOT BETWEEN 1 AND 255
           OR part IN ('.', '..') OR strpos(part, E'\\') <> 0
           OR lower(rtrim(split_part(part, ':', 1), ' .')) IN ('.git', 'git~1')
    )
$$;

CREATE TABLE hive_workers (
    repository text NOT NULL REFERENCES csf_hive_repositories(name) ON DELETE CASCADE,
    worker text NOT NULL DEFAULT gen_random_uuid()::text,
    base_commit text NOT NULL,
    memory_start bigint NOT NULL CHECK (memory_start >= 0 AND memory_start % 4096 = 0),
    memory_end bigint NOT NULL CHECK (memory_end >= memory_start AND memory_end % 4096 = 0),
    max_file_size integer NOT NULL CHECK (max_file_size BETWEEN 0 AND 536870911),
    PRIMARY KEY (repository, worker)
);

-- Both address spaces and files are private to one worker until publication.
CREATE TABLE hive_working_entries (
    repository text NOT NULL,
    worker text NOT NULL,
    parent text NOT NULL,
    name text NOT NULL,
    kind text NOT NULL DEFAULT 'regular' CHECK (kind IN ('regular', 'executable', 'symlink')),
    content bytea NOT NULL,
    PRIMARY KEY (repository, worker, parent, name),
    FOREIGN KEY (repository, worker) REFERENCES hive_workers ON DELETE CASCADE,
    CHECK (CASE parent
        WHEN 'memory' THEN kind = 'regular' AND name ~ '^[0-9a-f]{13}000$' AND octet_length(content) = 4096
        WHEN 'files' THEN hive_valid_path(name)
        ELSE false END),
    CHECK (kind <> 'symlink' OR content = ''::bytea OR hive_valid_path(convert_from(content, 'UTF8')))
);
