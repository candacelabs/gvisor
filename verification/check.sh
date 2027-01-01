#!/bin/bash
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

set -euo pipefail
cd "$(dirname "$0")/.."

# Go 1.27.4 and Gobra v26.09.
go_image=golang@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280
gobra_image=ghcr.io/viperproject/gobra@sha256:5e96431b06c2e6209aa767df9153bb4cf8b2620598598f1d7d3f3a74c09c14f9
run=(docker run --rm --read-only --network=none --cap-drop=ALL
     --security-opt=no-new-privileges --user="$(id -u):$(id -g)" --cpus=2
     --memory=2g --pids-limit=192)

tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT
"${run[@]}" --tmpfs=/tmp:rw,exec,nosuid,size=512m -e GOCACHE=/tmp/build \
    -v "$PWD/verification:/src/verification:ro" -v "$PWD/pkg/sentry:/src/pkg/sentry:ro" \
    -w /src -e GO111MODULE=off "$go_image" go run verification/extract.go > "$tmp/limits.gobra"
"${run[@]}" --tmpfs=/tmp:rw,nosuid,size=128m -v "$tmp:/proof" \
    "$gobra_image" --overflow --checkConsistency --noassumeInjectivityOnInhale \
    --packageTimeout 2m -g /proof -i /proof/limits.gobra

# Gobra can exit successfully on a timeout before it registers any obligations.
if ! jq -e '
    all(.[]; .trusted == false and .abstract == false and
        (.viperMembers | length > 0 and all(.[]; .hasBody and .verified and .success)))
    and ((["limits.*LimitSet.Get", "limits.*LimitSet.GetCapped", "limits.*LimitSet.GetCopy",
           "limits.*LimitSet.Set", "limits.*LimitSet.pollRejects", "limits.*LimitSet.pollAfterUpdates",
           "limits.*LimitSet.pollInCopy", "limits.limitAt", "limits.newFDAtGuard"] - map(.name)) == [])
' "$tmp/stats.json" >/dev/null; then
    echo "Gobra did not verify all required bodies." >&2
    exit 1
fi
