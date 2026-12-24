# SPDX-License-Identifier: MIT
# Copyright (C) 2026 The go-mtec2mqtt Authors.
# Home Assistant add-on Dockerfile (local-build FALLBACK path).
#
# PREFERRED PATH: do not build this file at all. Instead let the Supervisor
# pull the pre-built multi-arch image referenced by `image:` in
# addon/config.yaml (ghcr.io/sukramj/go-mtec2mqtt-addon-{arch}). Those images
# are produced by .github/workflows/addon-image.yml. See addon/README.md for
# the full rationale.
#
# FALLBACK PATH (this file): a self-contained multi-stage build that compiles
# the Go binary itself and lands it on a Home Assistant base image so bashio is
# available to script/run.sh.
#
# IMPORTANT — BUILD CONTEXT ASSUMPTION:
#   The Go sources live at the REPOSITORY ROOT, not inside addon/. The builder
#   stage below therefore assumes the Docker build context is the repository
#   root (so `COPY . .` brings in go.mod, cmd/, internal/, and registers.yaml).
#   Home Assistant's local add-on builder normally uses the add-on directory
#   (addon/) as the build context, which would NOT contain the Go sources — so
#   this Dockerfile cannot be built by the stock local-add-on flow. It IS
#   buildable manually with the repo root as context, e.g.:
#
#     docker build \
#       --build-arg BUILD_FROM=ghcr.io/home-assistant/amd64-base:latest \
#       -f addon/Dockerfile -t go-mtec2mqtt-addon .
#
#   For Home Assistant installs, use the PREFERRED GHCR image path instead.

# BUILD_FROM (the per-arch HA base image) is consumed by the runtime stage's
# `FROM ${BUILD_FROM}`. An ARG used in a FROM must be declared *before the first
# FROM* to be a global build arg; declaring it only next to the runtime FROM
# leaves it blank. addon-image.yml passes it per arch.
ARG BUILD_FROM

# ---------- Stage 1: build the Go binary ----------
# Pinned to match the project's Go toolchain (see go.mod / root Dockerfile).
FROM golang:1.27.5-alpine AS builder
WORKDIR /src

# Cache module downloads independently of source changes.
COPY go.mod go.sum ./
RUN go mod download

# Repo-root build context: brings in cmd/, internal/, registers.yaml.
COPY . .

ARG VERSION=addon
ARG COMMIT=none
ARG BUILD_DATE=unknown

# Static, CGO-free binary so it runs unmodified on the HA base image.
ENV CGO_ENABLED=0
RUN go build -trimpath \
      -ldflags="-s -w \
        -X github.com/SukramJ/go-mtec2mqtt/internal/version.Version=${VERSION} \
        -X github.com/SukramJ/go-mtec2mqtt/internal/version.Commit=${COMMIT} \
        -X github.com/SukramJ/go-mtec2mqtt/internal/version.BuildDate=${BUILD_DATE}" \
      -o /out/mtec2mqtt ./cmd/mtec2mqtt

# ---------- Stage 2: Home Assistant add-on runtime ----------
# BUILD_FROM is passed as a build argument (addon-image.yml, or --build-arg
# for a manual build); the Supervisor does not supply it.
ARG BUILD_FROM
FROM ${BUILD_FROM}

# The daemon resolves the catalog from its working directory (registers.yaml
# is looked up next to the binary and then in the CWD), so place the file in
# /app and make /app the WORKDIR below.
COPY --from=builder /out/mtec2mqtt /usr/bin/mtec2mqtt
COPY --from=builder /src/registers.yaml /app/registers.yaml
COPY --from=builder /src/LICENSE /src/LICENSE.registers /src/LICENSE.registers.GPL-3.0 /src/NOTICE.md /app/

# Run from /app so the default relative catalog path resolves; the daemon
# itself otherwise needs no writable working directory.
WORKDIR /app

# Add-on entrypoint: reads /data/options.json and exec's the daemon.
COPY script/run.sh /run.sh
RUN chmod +x /run.sh

# Diagnostic web UI served through Ingress.
EXPOSE 8080

# Add-on image labels (BUILD_ARCH / BUILD_VERSION are build arguments; the
# defaults keep manual builds from failing).
ARG BUILD_ARCH=amd64
ARG BUILD_VERSION=dev
LABEL \
  io.hass.version="${BUILD_VERSION}" \
  io.hass.type="addon" \
  io.hass.arch="${BUILD_ARCH}"

CMD ["/run.sh"]
