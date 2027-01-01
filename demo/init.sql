\set csf `cat /workspace/csf`
\set writer `cat /workspace/writer`
\set reader `cat /workspace/reader`
CREATE ROLE csf LOGIN PASSWORD :'csf';
CREATE ROLE csf_metrics_writer LOGIN PASSWORD :'writer';
CREATE ROLE csf_metrics_reader LOGIN PASSWORD :'reader';
ALTER ROLE csf_metrics_reader SET default_transaction_read_only = on;
CREATE DATABASE csf OWNER csf;
CREATE DATABASE csf_metrics;
REVOKE ALL ON DATABASE postgres, template1, csf, csf_metrics FROM PUBLIC;
GRANT CONNECT ON DATABASE csf TO csf;
GRANT CONNECT ON DATABASE csf_metrics TO csf_metrics_writer, csf_metrics_reader;

\connect csf
CREATE EXTENSION IF NOT EXISTS timescaledb;
CREATE EXTENSION vector;
CREATE EXTENSION pgcrypto;
CREATE EXTENSION pg_stat_statements;
SET ROLE csf;
\ir schema.inc
\ir worker.inc
INSERT INTO csf_hive_repositories VALUES ('demo', now());

-- Count only prepared Hive operations. Exclude the observer's own queries.
CREATE VIEW shell_io AS
SELECT coalesce(sum(calls) FILTER (WHERE op IN ('ReadFile', 'FileSize')), 0)::bigint AS reads,
       coalesce(sum(calls) FILTER (WHERE op IN ('WriteFile', 'TruncateFile')), 0)::bigint AS writes,
       coalesce(sum(shared_blks_read), 0)::bigint AS misses,
       coalesce(sum(shared_blks_hit), 0)::bigint AS hits,
       coalesce(sum(shared_blks_dirtied), 0)::bigint AS dirtied,
       coalesce(sum(total_exec_time), 0) AS sql_ms
FROM (SELECT *, split_part(query, ' ', 3) AS op FROM pg_stat_statements
      WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
        AND userid = current_user::regrole AND toplevel AND query LIKE '-- name: %') AS statements;

\connect csf_metrics
REVOKE ALL ON SCHEMA public FROM PUBLIC;
CREATE SCHEMA metrics;
GRANT USAGE ON SCHEMA metrics TO csf_metrics_reader, csf_metrics_writer;
CREATE TABLE metrics.shell (
    time timestamptz NOT NULL DEFAULT clock_timestamp(),
    boot uuid NOT NULL, command bigint NOT NULL, status integer NOT NULL,
    elapsed_us bigint NOT NULL, reads bigint NOT NULL, writes bigint NOT NULL,
    misses bigint NOT NULL, hits bigint NOT NULL, dirtied bigint NOT NULL, sql_ms double precision NOT NULL
);
CREATE TABLE metrics.exec (
    time timestamptz NOT NULL, boot uuid NOT NULL, command bigint NOT NULL,
    pid integer NOT NULL, executable text NOT NULL,
    finished timestamptz, result text
);
CREATE INDEX ON metrics.exec (boot, pid) WHERE finished IS NULL;
CREATE INDEX ON metrics.exec (time);
CREATE INDEX ON metrics.shell (time);
GRANT INSERT ON metrics.shell, metrics.exec TO csf_metrics_writer;
GRANT SELECT (boot, pid, finished), UPDATE (finished, result) ON metrics.exec TO csf_metrics_writer;
GRANT SELECT ON metrics.shell, metrics.exec TO csf_metrics_reader;
