# deploy/sandbox-image/Dockerfile is the real build definition
# internal/app/sessionactor/dispatch.go's own defaultBaseImage doc comment
# names as not-yet-existing ("today a placeholder tag; its real build
# definition is where these land") — §27.7 ("toolchain in images", Step
# 74) is what actually lands it, since nothing before this Step needed a
# concrete image to point ports.CreateSpec.Image at.
#
# Scope, stated as plainly as §27.7 itself states it: "a content addition
# to the base sandbox image, no new architecture... That is the entire
# design; stating more would be manufacturing complexity." This file
# builds the ONE base image every cold boot and every per-repo prebuild
# (§19) starts FROM — not a per-repo-set prebuild itself (§19's own build
# service layers repo clones/dependency caches on TOP of this, external
# to this repository, per that section's own "external, opaque-to-this-
# repo build service" boundary). Nothing here is provider-specific: the
# provider (Modal today, §4.1) only ever needs an image REFERENCE
# (ports.CreateSpec.Image) — how that reference gets built and pushed to
# wherever the provider pulls images from is this file's own job, wired
# into a real registry/CI pipeline as a later, separate operational
# concern (out of THIS Step's scope, same as every other "external build
# service" boundary this plan already draws).
#
# Versions are pinned throughout (§27.7: "Versions pinned and visible via
# the boot fingerprint's existing image digest", §5.3). The image cannot
# name its own digest, since a value written into it changes the digest
# it would name: a gen reports the digest the control plane states in
# SESSION_CONFIG, the one named by the reference it booted
# (NARVI_SANDBOX_BASE_IMAGE, given as name@sha256:... where the
# deployment publishes this image), so a content change to this file
# shows as a new digest once the deployment points at it. Every ARG
# below is the ONE place its own version lives — bump here, rebuild,
# done. The pi stage's versions are the exception: they live in
# piruntime/package.json, which CI and the control plane read too. The
# builder stage's NARVI_COMMIT is not a pin: it names the commit being
# built, which the agent reports as its version.
#
# Three named stages, not one: builder (compiles sandbox-agent) feeds only
# the FINAL stage at the bottom, never runtime-base/toolchain below — so
# `docker build --target=runtime-base` (what .github/workflows/ci.yml's
# own sandbox-image job builds on every PR touching this directory, Step
# 74's own adversarial review, Finding 2) never triggers a Go compile, and
# never pulls in Node/Playwright/Chromium/the cloud SDKs either, because
# those live in the LATER toolchain stage. It builds ONLY debian-slim +
# the apt layer + the Docker CLI/engine binaries: the exact two layers
# Finding 1's own dockerd-can't-start bug lived in (missing docker-proxy/
# docker-init in the tarball install list; missing iptables in the apt
# list), cheaply and on every relevant PR instead of only in a full,
# ~1GB, Chromium-inclusive image build. The default `docker build .` (no
# --target) still walks all three stages in the same order as before this
# was split apart -- byte-for-byte the same layer stack, just grouped
# under names. A fourth stage, pi (FROM runtime-base), installs the agent
# runtime under /opt/narvi/pi; the final stage copies that directory from
# it, and the same CI job builds it alone with `--target=pi`.

# Must track this repo's own go.mod "go" directive -- go.mod's own tool
# directive (Go's own module-scoped tool-dependency mechanism, backing
# `go tool go-jsonschema`/`go tool sqlc`, Makefile) requires a matching
# or newer Go toolchain to even parse.
FROM golang:1.26-bookworm AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# NARVI_COMMIT names the commit this build compiles, as its hex name, full
# or abbreviated (`docker build --build-arg NARVI_COMMIT="$(git rev-parse
# HEAD)"`). The linker writes it into the binary, which reports it as its
# version in its boot fingerprint and its ready (technical plan §5.3,
# internal/sandboxagent/boot.AgentVersion, `sandbox-agent version`);
# without it the binary reports "dev". Declared after the module download
# so a new commit reuses that layer. The whole value is checked, not
# line by line: anything but 7 to 64 lowercase hex digits, a newline
# included, fails the build, so the -X flag only ever carries a commit.
ARG NARVI_COMMIT=""
# CGO_ENABLED=0: a static binary, the same posture §1's own "static
# binary shipped into sandbox images" repo-layout comment already
# documents for cmd/sandbox-agent.
RUN ldflags="" && \
    if [ -n "$NARVI_COMMIT" ]; then \
        case "$NARVI_COMMIT" in *[!0-9a-f]*) false ;; esac && \
            [ "${#NARVI_COMMIT}" -ge 7 ] && [ "${#NARVI_COMMIT}" -le 64 ] || \
            { echo "NARVI_COMMIT is not a commit's hex name: $NARVI_COMMIT" >&2; exit 1; }; \
        ldflags="-X github.com/narvidev/narvi/internal/sandboxagent/boot.stampedAgentVersion=$NARVI_COMMIT"; \
    fi && \
    CGO_ENABLED=0 go build -trimpath -ldflags "$ldflags" -o /out/sandbox-agent ./cmd/sandbox-agent

# runtime-base: debian-slim, the OS package layer, and the Docker CLI/
# engine binaries -- nothing else. See this file's own top doc comment
# for why this boundary exists where it does (right after the Docker
# layer, ahead of everything in the toolchain stage below): it is the
# CI-targetable stage that reproduces Finding 1 cheaply.
FROM debian:bookworm-slim AS runtime-base

# Docker CLI/engine (§27.7: "the Docker CLI/engine binaries... daemon
# dormant unless §27.5's flag is set") — Docker's own official static
# binary tarball, pinned; the daemon this ships is never started by this
# image itself (internal/sandboxagent/boot.RunDocker, §27.5, is the ONLY
# thing that ever execs dockerd, and only when SessionConfig.Docker is
# true).
ARG DOCKER_VERSION=27.3.1

# git: not named in §27.7's own bullet list, but load-bearing and worth
# recording explicitly here rather than leaving it an implicit apt
# transitive dependency — internal/sandboxagent/gitclone shells out to a
# real `git` binary for every clone/sync this codebase does (§3.4), and
# has since Step 13, long before this Step's own toolchain additions.
#
# iptables (+ ip6tables, same bookworm package): dockerd's own bridge
# network driver hard-requires the `iptables` binary on PATH to program
# the NAT/filter chains a container network needs — debian:bookworm-slim
# ships neither by default. Without this, `dockerd` gets past its own
# config validation (see docker-proxy below) only to die immediately
# after with "failed to register \"bridge\" driver: failed to create NAT
# chain DOCKER: iptables not found" — reproduced empirically against this
# exact image during Step 74's own adversarial review. Not a privileged-
# mode workaround: this is the same unprivileged dockerd §27.5 already
# runs, just with the OS package its own default bridge driver needs.
RUN apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates curl unzip xz-utils git iptables \
    && rm -rf /var/lib/apt/lists/*

# --- Docker CLI/engine binaries (dockerd itself never started here) ---
#
# All SEVEN binaries the docker-${DOCKER_VERSION}.tgz tarball ships are
# installed, not just the five that look load-bearing at a glance:
# docker-proxy and docker-init are both required, not optional add-ons.
# docker-proxy's absence is fatal at dockerd's own CONFIG VALIDATION step
# (before any socket is created), not merely at port-publish time as its
# name might suggest — dockerd 27.3.1 refuses to start at all without it:
# "invalid userland-proxy-path: userland-proxy is enabled, but userland-
# proxy-path is not set". Disabling the userland proxy via a daemon flag
# instead of shipping the binary is deliberately NOT done here (see
# boot.RunDocker's own "no Args, deliberately" doc comment) — this
# installs what dockerd's own documented defaults expect to find.
# docker-init is dockerd's own default init process for
# --init-shorthand containers; shipping it alongside costs one more
# `install` line and avoids a second, narrower failure mode later.
# Both were reproduced empirically missing (via `tar -tzf`) and fatal
# (via a real `dockerd` run) during Step 74's own adversarial review.
RUN ARCH="$(dpkg --print-architecture)" && \
    case "$ARCH" in \
        amd64) DOCKER_ARCH=x86_64 ;; \
        arm64) DOCKER_ARCH=aarch64 ;; \
        *) echo "unsupported architecture: $ARCH" >&2; exit 1 ;; \
    esac && \
    curl -fsSL "https://download.docker.com/linux/static/stable/${DOCKER_ARCH}/docker-${DOCKER_VERSION}.tgz" \
        -o /tmp/docker.tgz && \
    tar -xzf /tmp/docker.tgz -C /tmp && \
    install -m 0755 /tmp/docker/docker /usr/local/bin/docker && \
    install -m 0755 /tmp/docker/dockerd /usr/local/bin/dockerd && \
    install -m 0755 /tmp/docker/containerd /usr/local/bin/containerd && \
    install -m 0755 /tmp/docker/containerd-shim-runc-v2 /usr/local/bin/containerd-shim-runc-v2 && \
    install -m 0755 /tmp/docker/runc /usr/local/bin/runc && \
    install -m 0755 /tmp/docker/docker-proxy /usr/local/bin/docker-proxy && \
    install -m 0755 /tmp/docker/docker-init /usr/local/bin/docker-init && \
    rm -rf /tmp/docker /tmp/docker.tgz

# pi: the agent runtime that replaces OpenCode (technical plan §45.3),
# with the Node it runs on and the rg and fd its search tools use. Every
# version and checksum is read with jq from piruntime/package.json, the
# one place they are pinned (docs/DECISIONS.md), so nothing below names
# one: piruntime's own tests fail on a copy written here. Node is pi's
# own, at a fixed path apart from the repositories' Node 20 in the
# toolchain stage; each download is checked against the pin's SHA-256
# before it is unpacked. pi and every package it needs come from the
# committed lockfile (`npm ci`, install scripts off); `pi update` never
# runs. The agent directory holds only bin/rg and bin/fd, where pi looks
# for them before PATH, so it never downloads its own, and the auth.json
# symlink described below. Everything under
# /opt/narvi/pi is owned by root and read-only. Its own stage, FROM
# runtime-base, so jq stays out of the image and CI's sandbox-image job
# can build and check it alone (`--target=pi`); the final stage copies
# /opt/narvi/pi and nothing else.
FROM runtime-base AS pi

RUN apt-get update && apt-get install -y --no-install-recommends jq \
    && rm -rf /var/lib/apt/lists/*

COPY piruntime/package.json piruntime/package-lock.json /opt/narvi/pi/runtime/
COPY piruntime/extension/ /opt/narvi/pi/runtime/extension/
WORKDIR /opt/narvi/pi/runtime

# --- Node, by the pin's version and its SHA-256 for this architecture ---
RUN ARCH="$(dpkg --print-architecture)" && \
    case "$ARCH" in \
        amd64) NODE_ARCH=x64 ;; \
        arm64) NODE_ARCH=arm64 ;; \
        *) echo "unsupported architecture: $ARCH" >&2; exit 1 ;; \
    esac && \
    NODE_VERSION="$(jq -er .engines.node package.json)" && \
    NODE_SHA256="$(jq -er ".narvi.node.${ARCH}" package.json)" && \
    curl -fsSL "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${NODE_ARCH}.tar.xz" \
        -o /tmp/node.tar.xz && \
    echo "${NODE_SHA256}  /tmp/node.tar.xz" | sha256sum -c - && \
    mkdir -p /opt/narvi/pi/node && \
    tar -xJf /tmp/node.tar.xz -C /opt/narvi/pi/node --strip-components=1 --no-same-owner && \
    rm /tmp/node.tar.xz && \
    test "$(/opt/narvi/pi/node/bin/node --version)" = "v${NODE_VERSION}"

# --- pi, from the committed lockfile, on that Node ---
RUN PATH="/opt/narvi/pi/node/bin:${PATH}" NO_UPDATE_NOTIFIER=1 npm_config_update_notifier=false \
        npm ci --ignore-scripts --omit=dev --no-audit --no-fund && \
    rm -rf /root/.npm

# --- rg and fd, by the pin's version, release target and SHA-256 ---
RUN ARCH="$(dpkg --print-architecture)" && \
    mkdir -p /opt/narvi/pi/bin && \
    for TOOL in rg fd; do \
        VERSION="$(jq -er ".narvi.tools.${TOOL}.version" package.json)" && \
        TARGET="$(jq -er ".narvi.tools.${TOOL}.${ARCH}.target" package.json)" && \
        SHA256="$(jq -er ".narvi.tools.${TOOL}.${ARCH}.sha256" package.json)" && \
        case "$TOOL" in \
            rg) DIR="ripgrep-${VERSION}-${TARGET}"; \
                URL="https://github.com/BurntSushi/ripgrep/releases/download/${VERSION}/${DIR}.tar.gz" ;; \
            fd) DIR="fd-v${VERSION}-${TARGET}"; \
                URL="https://github.com/sharkdp/fd/releases/download/v${VERSION}/${DIR}.tar.gz" ;; \
        esac && \
        curl -fsSL "$URL" -o "/tmp/${TOOL}.tar.gz" && \
        echo "${SHA256}  /tmp/${TOOL}.tar.gz" | sha256sum -c - && \
        tar -xzf "/tmp/${TOOL}.tar.gz" -C /tmp && \
        install -m 0755 "/tmp/${DIR}/${TOOL}" "/opt/narvi/pi/bin/${TOOL}" && \
        "/opt/narvi/pi/bin/${TOOL}" --version | head -n 1 | grep -q " ${VERSION}" && \
        rm -rf "/tmp/${TOOL}.tar.gz" "/tmp/${DIR}" || exit 1; \
    done

# --- the template agent directory, and everything read-only ---
# This directory is the template every pi process's own agent directory
# copies (piruntime.Slot, under /run/narvi/pi/proc/<n>/agent): bin/rg and
# bin/fd linking to the pinned tools, and auth.json linking to the file the
# sandbox agent resets to {} before every spawn, in a directory the
# runtime's user owns (piruntime.TemplateAuthPath here, the slot's own
# auth/auth.json in a slot): pi locks auth.json by creating a lock
# directory beside the resolved file, and with no lock it selects no model.
# It never holds a credential; keys reach pi by environment
# (docs/DECISIONS.md). pi is never given this directory itself.
RUN mkdir -p /opt/narvi/pi/agent/bin && \
    ln -s /opt/narvi/pi/bin/rg /opt/narvi/pi/agent/bin/rg && \
    ln -s /opt/narvi/pi/bin/fd /opt/narvi/pi/agent/bin/fd && \
    ln -s /run/narvi/pi/auth/auth.json /opt/narvi/pi/agent/auth.json && \
    chown -R root:root /opt/narvi/pi && \
    chmod -R a-w /opt/narvi/pi

# toolchain: runtime-base plus every other §27.7 toolchain addition
# (Node/typescript-language-server/typescript, Playwright+Chromium, the
# three cloud exec-credential plugins; ripgrep comes from the pi stage
# above, pinned with pi). Split into its own
# stage purely so runtime-base above stays CI-targetable without dragging
# these in — no behavioral difference for the default `docker build .`:
# the final stage below still layers FROM this one, so the shipped image
# is the same set of layers, in the same order, as before this file was
# split into named stages.
FROM runtime-base AS toolchain

# --- §27.7's own named additions, each pinned ---

# typescript-language-server + typescript (§27.7: "typescript-language-
# server (+ typescript)") — installed via npm, which needs Node.js first;
# Node's own LTS line, pinned.
ARG NODE_MAJOR=20
ARG TYPESCRIPT_LANGUAGE_SERVER_VERSION=4.3.3
ARG TYPESCRIPT_VERSION=5.6.3
# Playwright + Chromium (§27.7: "installed with its OS deps, pinned") —
# the npm package version also pins the exact Chromium build `playwright
# install` fetches; the two must move together, never independently.
ARG PLAYWRIGHT_VERSION=1.48.2
# §27.4's three cloud exec-credential plugins (§27.7: "the three cloud
# exec-credential plugins") — the exact three §27.4 names: the AWS CLI
# itself (whose `aws eks get-token` subcommand IS the EKS exec plugin,
# not a separate binary), gke-gcloud-auth-plugin (installed via a pinned
# gcloud SDK release), and kubelogin (Azure workload-identity mode).
ARG AWSCLI_VERSION=2.19.4
ARG GCLOUD_VERSION=502.0.0
ARG KUBELOGIN_VERSION=0.2.4

# --- Node.js (a prerequisite for typescript-language-server/typescript/
# Playwright below, not itself one of §27.7's named additions) ---
RUN curl -fsSL "https://deb.nodesource.com/setup_${NODE_MAJOR}.x" | bash - && \
    apt-get install -y --no-install-recommends nodejs && \
    rm -rf /var/lib/apt/lists/*

# --- typescript-language-server + typescript ---
RUN npm install -g \
        "typescript-language-server@${TYPESCRIPT_LANGUAGE_SERVER_VERSION}" \
        "typescript@${TYPESCRIPT_VERSION}"

# --- Playwright + Chromium, with its OS deps ---
# `playwright install --with-deps chromium` is Playwright's own
# documented mechanism for installing exactly the OS packages ITS pinned
# browser build needs (this varies by Playwright version and OS release,
# which is precisely why it is delegated to Playwright's own installer
# rather than this Dockerfile guessing at an apt package list of its
# own) -- chromium only (§27.7 names no other browser), never the
# firefox/webkit siblings this same CLI could also fetch.
RUN npm install -g "playwright@${PLAYWRIGHT_VERSION}" && \
    npx playwright install --with-deps chromium

# --- §27.4's three cloud exec-credential plugins ---
RUN ARCH="$(dpkg --print-architecture)" && \
    case "$ARCH" in \
        amd64) AWS_ARCH=x86_64 ;; \
        arm64) AWS_ARCH=aarch64 ;; \
        *) echo "unsupported architecture: $ARCH" >&2; exit 1 ;; \
    esac && \
    curl -fsSL "https://awscli.amazonaws.com/awscli-exe-linux-${AWS_ARCH}-${AWSCLI_VERSION}.zip" \
        -o /tmp/awscliv2.zip && \
    unzip -q /tmp/awscliv2.zip -d /tmp && \
    /tmp/aws/install && \
    rm -rf /tmp/awscliv2.zip /tmp/aws

RUN ARCH="$(dpkg --print-architecture)" && \
    curl -fsSL "https://dl.google.com/dl/cloudsdk/channels/rapid/downloads/google-cloud-cli-${GCLOUD_VERSION}-linux-${ARCH}.tar.gz" \
        -o /tmp/gcloud.tar.gz && \
    tar -xzf /tmp/gcloud.tar.gz -C /opt && \
    /opt/google-cloud-sdk/install.sh --quiet --path-update=false --usage-reporting=false && \
    /opt/google-cloud-sdk/bin/gcloud --quiet components install gke-gcloud-auth-plugin && \
    ln -s /opt/google-cloud-sdk/bin/gke-gcloud-auth-plugin /usr/local/bin/gke-gcloud-auth-plugin && \
    rm -rf /tmp/gcloud.tar.gz

RUN ARCH="$(dpkg --print-architecture)" && \
    curl -fsSL "https://github.com/Azure/kubelogin/releases/download/v${KUBELOGIN_VERSION}/kubelogin-linux-${ARCH}.zip" \
        -o /tmp/kubelogin.zip && \
    unzip -q /tmp/kubelogin.zip -d /tmp && \
    install -m 0755 "/tmp/bin/linux_${ARCH}/kubelogin" /usr/local/bin/kubelogin && \
    rm -rf /tmp/kubelogin.zip /tmp/bin

FROM toolchain

# --- pi, its Node, rg and fd (the pi stage above) ---
COPY --from=pi /opt/narvi/pi /opt/narvi/pi
RUN ln -s /opt/narvi/pi/bin/rg /usr/local/bin/rg && \
    ln -s /opt/narvi/pi/bin/fd /usr/local/bin/fd

# --- sandbox-agent itself ---
COPY --from=builder /out/sandbox-agent /usr/local/bin/sandbox-agent

ENTRYPOINT ["/usr/local/bin/sandbox-agent"]
