#!/usr/bin/env bash
# Copyright 2027 The gVisor Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Start an isolated socket-only cluster and remove it when the demo exits.
state=${XDG_STATE_HOME:-$HOME/.local/state}
mkdir -p "$state"
dir=$(mktemp -d "$state/hive.XXXXXXXX")
wrap=()
bin=${PG_BIN:-/usr/lib/postgresql/17/bin}
if [[ ! -x $bin/initdb && -z ${PG_BIN:-} ]]; then
    if command -v initdb >/dev/null; then
        bin=$(dirname "$(command -v initdb)")
    elif [[ -L .initdb ]]; then
        # Optional local Nix store on hosts without a global /nix mount.
        path=$(realpath .initdb)
        bin=/nix/store/${path#*/store/}
        bin=${bin%/initdb}
        wrap=(bwrap --ro-bind "${path%/store/*}" /nix --ro-bind /etc /etc --ro-bind /usr /usr
              --symlink usr/bin /bin --symlink usr/lib /lib --symlink usr/lib64 /lib64
              --dev /dev --proc /proc --bind "$dir" "$dir" --chdir "$dir")
    fi
fi
pg() { "${wrap[@]}" "$bin/$1" "${@:2}"; }
sql() { pg psql -XqAt -v ON_ERROR_STOP=1 -U postgres -h "$dir/socket" -p 5432 -d "$@"; }
cleanup() {
    if [[ -f $dir/db/postmaster.pid ]]; then
        pg pg_ctl -w -D "$dir/db" -m fast stop >/dev/null || return 1
    fi
    rm -rf "$dir"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
mkdir "$dir/socket"
pg postgres --version | grep -q ' 17\.'
pg initdb -D "$dir/db" --no-locale -E UTF8 -U postgres -A trust >/dev/null
cat >> "$dir/db/postgresql.conf" <<EOF
listen_addresses = ''
port = 5432
unix_socket_directories = '$dir/socket'
unix_socket_permissions = 0700
log_line_prefix = ''
log_parameter_max_length = 0
EOF
pg pg_ctl -w -D "$dir/db" -l "$dir/pg.log" start >/dev/null
