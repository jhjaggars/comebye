# A comebye worker host as an OpenShell sandbox image (Kubernetes driver).
# Build: tools/worker/openshell/build.sh   (tag = the comebye release it contains)
FROM docker.io/library/debian:12-slim
# The image tag IS this version: the hub and its workers must run the same comebye.
ARG COMEBYE_VERSION=v0.5.12
ARG TS_VERSION=1.92.5
ARG PI_VERSION=1.5.0
ARG NODE_VERSION=v22.20.0
# herdr is pinned: the SHA-256 sums below belong to this release (same as tools/worker/scripts/bootstrap-user.sh).
ARG HERDR_VERSION=0.9.5
# comebye's own claude, for streamed agents: the version comebye pins
# (internal/driver/claude.Version), checked against its SHA-256 below. The
# claude on PATH (herdr's agents') comes from Claude Code's installer.
ARG CLAUDE_VERSION=2.1.352
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl git jq openssh-client socat procps iproute2 xz-utils bash tinyproxy \
 && rm -rf /var/lib/apt/lists/*
# Everything lives in /usr/local: on Kubernetes a PVC masks /sandbox, and the
# image root is read-only to the workload.
RUN set -eux; \
    case "$(uname -m)" in x86_64) arch=amd64; narch=x64; hsha=14d9e8bc8b4a9e0118d77c32266f76d461f09b40342eb23752960bd89f59929d; csha=8bc94a846d365351c589c3e249b3c15de0f4fa7b17e32b903ad137d9cfdfa2fa ;; aarch64) arch=arm64; narch=arm64; hsha=17d7536f2da50859523680ef279dffcac8e4a235f4e46fe8da6c2ec44141897c; csha=c8cb45c2b0d99c8ff8c8d5c82bee3164a367da500de74635afb656278edf8588 ;; *) exit 1 ;; esac; \
    base=https://github.com/jhjaggars/comebye/releases/download/${COMEBYE_VERSION}; \
    a=comebye_linux_${arch}.tar.gz; cd /tmp; curl -fsSL $base/$a -o $a; curl -fsSL $base/SHA256SUMS -o SUMS; \
    grep " \*\?$a\$" SUMS | sha256sum -c -; \
    tar -xzf $a; install -m0755 comebye_linux_${arch}/comebye /usr/local/bin/comebye; rm -rf comebye_linux_* SUMS; cd /; \
    curl -fsSL https://pkgs.tailscale.com/stable/tailscale_${TS_VERSION}_${arch}.tgz | tar -xz -C /tmp; \
    install -m0755 /tmp/tailscale_${TS_VERSION}_${arch}/tailscale /tmp/tailscale_${TS_VERSION}_${arch}/tailscaled /usr/local/bin/; rm -rf /tmp/tailscale_*; \
    curl -fsSL https://github.com/herdrdev/herdr/releases/download/v${HERDR_VERSION}/herdr-linux-$(uname -m) -o /tmp/herdr; \
    echo "$hsha  /tmp/herdr" | sha256sum -c -; install -m0755 /tmp/herdr /usr/local/bin/herdr; rm /tmp/herdr; \
    curl -fsSL https://nodejs.org/dist/${NODE_VERSION}/node-${NODE_VERSION}-linux-${narch}.tar.xz | tar -xJ -C /usr/local --strip-components=1; \
    npm install -g @earendil-works/pi-coding-agent@${PI_VERSION}; \
    curl -fsSL https://claude.ai/install.sh | HOME=/tmp/cl bash; \
    cp -L /tmp/cl/.local/bin/claude /usr/local/bin/claude; rm -rf /tmp/cl; \
    cdir=/usr/local/lib/comebye/claude/${CLAUDE_VERSION}; mkdir -p $cdir; \
    curl -fsSL https://downloads.claude.ai/claude-code-releases/${CLAUDE_VERSION}/linux-${narch}/claude -o $cdir/claude; \
    echo "$csha  $cdir/claude" | sha256sum -c -; chmod 0755 $cdir/claude; \
    comebye -version | head -1; tailscaled --version | head -1; herdr --version; pi --version
COPY comebye-sandbox-init /usr/local/bin/comebye-sandbox-init
RUN chmod 0755 /usr/local/bin/comebye-sandbox-init \
 && groupadd -g 1000 sandbox && useradd -m -u 1000 -g sandbox -d /sandbox -s /bin/bash sandbox
LABEL org.opencontainers.image.source="https://github.com/jhjaggars/comebye" org.opencontainers.image.version="${COMEBYE_VERSION}"
USER sandbox
WORKDIR /sandbox
