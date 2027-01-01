-- Declarations for sqlc only. The Hive schema is managed externally.
CREATE TABLE csf_hive_repositories (
    name text PRIMARY KEY,
    created_at timestamptz NOT NULL
);

CREATE TABLE csf_hive_objects (
    repository text NOT NULL,
    hash text NOT NULL,
    type text NOT NULL,
    size bigint NOT NULL,
    content bytea NOT NULL,
    PRIMARY KEY (repository, hash)
);

CREATE TABLE csf_hive_refs (
    repository text NOT NULL,
    name text NOT NULL,
    target text NOT NULL,
    symbolic text NOT NULL,
    PRIMARY KEY (repository, name)
);

CREATE TABLE csf_hive_tree_indexes (
    repository text NOT NULL,
    tree text NOT NULL,
    files bigint NOT NULL,
    bytes bigint NOT NULL,
    PRIMARY KEY (repository, tree)
);

CREATE TABLE csf_hive_tree_paths (
    repository text NOT NULL,
    tree text NOT NULL,
    parent text NOT NULL,
    name text NOT NULL,
    kind text NOT NULL,
    blob text,
    size bigint,
    PRIMARY KEY (repository, tree, parent, name)
);
