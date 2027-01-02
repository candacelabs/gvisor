# PostgreSQL 17.11, TimescaleDB 2.31.0 (Apache), pgvector and pgcrypto.
FROM timescale/timescaledb-ha@sha256:f69fb2809deec71990bef7b3c462de13e712c2436ad3f0730637cb7790830964
LABEL dis.runtime="runsc"
LABEL dis.annotation.dev.gvisor.flag.host-uds="create"
LABEL dis.workspace="/workspace:ro"
LABEL dis.shell="/workspace/enter"
# Wait for the final server, after the entrypoint's temporary initdb server.
LABEL dis.post_create="timeout 90 sh -c 'until grep -qx postgres /proc/1/comm && pg_isready -q -U postgres; do sleep 1; done'"

# dis shell needs root for the nested runtime. The image entrypoint drops
# privileges to postgres before it initializes or opens the database.
USER root
RUN apt-get -o Dir::Etc::sourceparts=- update \
    && apt-get install -y --no-install-recommends gcc libc6-dev \
    && chmod g-w /usr/lib/postgresql/17/bin \
    && rm -rf /var/lib/apt/lists/* /docker-entrypoint-initdb.d \
    && ln -s /workspace/sql /docker-entrypoint-initdb.d
ENV POSTGRES_PASSWORD_FILE=/workspace/admin \
    POSTGRES_INITDB_ARGS="--auth=scram-sha-256 --no-locale --encoding=UTF8"
CMD ["postgres", "-c", "listen_addresses=", \
     "-c", "unix_socket_directories=/var/run/postgresql,/workspace/socket", \
     "-c", "shared_preload_libraries=timescaledb,pg_stat_statements", \
     "-c", "timescaledb.license=apache", "-c", "timescaledb.telemetry_level=off", \
     "-c", "timezone=UTC", "-c", "log_min_error_statement=panic"]
