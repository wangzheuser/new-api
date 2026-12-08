FROM oven/bun:1.4.0@sha256:5ff609364c049b54eb0ff560ec96319729a972078ef2c755d758f0c6ef89c2d6 AS builder

WORKDIR /build/web
COPY web/package.json web/bun.lock ./
COPY web/default/package.json ./default/package.json
COPY web/classic/package.json ./classic/package.json
ENV BUN_INSTALL_CACHE_DIR=/root/.bun/install/cache
RUN --mount=type=cache,id=new-api-linux-bun-default,target=/root/.bun/install/cache,sharing=locked bun install --frozen-lockfile
COPY ./web ./
COPY ./VERSION /build/VERSION
ARG RELEASE_VERSION
RUN version="$(cat /build/VERSION)" && \
    version="${version:-${RELEASE_VERSION:-dev-local}}" && \
    printf '%s' "$version" > /build/VERSION && \
    cd default && \
    DISABLE_ESLINT_PLUGIN=true VITE_REACT_APP_VERSION="$version" bun run build

FROM oven/bun:1@sha256:0733e50325078969732ebe3b15ce4c4be5082f18c4ac1a0f0ca4839c2e4e42a7 AS builder-classic

WORKDIR /build/web
COPY web/package.json web/bun.lock ./
COPY web/default/package.json ./default/package.json
COPY web/classic/package.json ./classic/package.json
ENV BUN_INSTALL_CACHE_DIR=/root/.bun/install/cache
RUN --mount=type=cache,id=new-api-linux-bun-classic,target=/root/.bun/install/cache,sharing=locked bun install --filter ./classic --frozen-lockfile
COPY web/default/scripts/verify-build-recovery.mjs ./default/scripts/verify-build-recovery.mjs
COPY ./web/classic ./classic
COPY ./web/shared ./shared
COPY ./VERSION /build/VERSION
ARG RELEASE_VERSION
RUN version="$(cat /build/VERSION)" && \
    version="${version:-${RELEASE_VERSION:-dev-local}}" && \
    printf '%s' "$version" > /build/VERSION && \
    cd classic && VITE_REACT_APP_VERSION="$version" bun run build

FROM golang:1.26.1-alpine@sha256:2389ebfa5b7f43eeafbd6be0c3700cc46690ef842ad962f6c5bd6be49ed82039 AS builder2
ENV GO111MODULE=on CGO_ENABLED=0 GOWORK=off GOMODCACHE=/go/pkg/mod GOCACHE=/root/.cache/go-build

ARG TARGETOS
ARG TARGETARCH
ENV GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64}
ENV GOEXPERIMENT=greenteagc

WORKDIR /build

ADD go.mod go.sum ./
# relaykit and tokenkit are local submodules referenced via replace; their
# go.mod files must be present for go mod download to resolve the main module graph.
ADD relaykit/go.mod ./relaykit/go.mod
ADD tokenkit/go.mod ./tokenkit/go.mod
RUN --mount=type=cache,id=new-api-linux-go-mod,target=/go/pkg/mod,sharing=locked \
    go mod download

COPY . .
COPY --from=builder /build/VERSION ./VERSION
COPY --from=builder /build/web/default/dist ./web/dist
RUN --mount=type=cache,id=new-api-linux-go-mod,target=/go/pkg/mod,sharing=locked \
    --mount=type=cache,id=new-api-linux-go-build,target=/root/.cache/go-build,sharing=locked \
    go build -p 4 -pgo="$(go list -m -f '{{.Dir}}' github.com/Calcium-Ion/moejs)/default.pgo" -ldflags "-s -w -X 'github.com/QuantumNous/new-api/common.Version=$(cat VERSION)'" -o new-api

FROM debian:bookworm-slim@sha256:f06537653ac770703bc45b4b113475bd402f451e85223f0f2837acbf89ab020a AS runtime-base

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata libasan8 wget \
    && rm -rf /var/lib/apt/lists/* \
    && update-ca-certificates

EXPOSE 3000
WORKDIR /data
ENTRYPOINT ["/new-api"]

# Local blue-green releases cross-compile the binary on the host and only use
# Docker to assemble the pinned linux/amd64 runtime image.
FROM runtime-base AS runtime-local

ARG RELEASE_VERSION
ARG RELEASE_REVISION

COPY new-api /
COPY LICENSE NOTICE THIRD-PARTY-LICENSES.md /licenses/

LABEL org.opencontainers.image.version="${RELEASE_VERSION}" \
      org.opencontainers.image.revision="${RELEASE_REVISION}"

FROM runtime-base AS runtime

COPY --from=builder2 /build/new-api /
COPY LICENSE NOTICE THIRD-PARTY-LICENSES.md /licenses/
