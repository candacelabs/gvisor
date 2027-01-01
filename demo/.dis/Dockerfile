FROM debian@sha256:7c7b2c966bc9ee8cedfeef67e0e279108992c77681fa595db4a9d65c06ccc587
LABEL dis.runtime="runsc"
LABEL dis.annotation.dev.gvisor.flag.host-uds="open"
LABEL dis.shell="/workspace/enter"

RUN apt-get update && apt-get install -y --no-install-recommends gcc libc6-dev vim-tiny \
    && rm -rf /var/lib/apt/lists/*
CMD ["sleep", "infinity"]
