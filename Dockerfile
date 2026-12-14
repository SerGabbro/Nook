# syntax=docker/dockerfile:1

# Build stages run on the build machine's native architecture and Go
# cross-compiles, so no QEMU emulation is needed for the multi-arch image.

# Base images are pinned to an exact version and digest. To update one:
#   docker buildx imagetools inspect <image>:<new tag> --format '{{.Manifest.Digest}}'
# and change tag and digest together.

# 1) Frontend (architecture independent)
FROM --platform=$BUILDPLATFORM node:26.13.1-alpine@sha256:6bd9ab43c0ec0190ca7b2d193906cb8b7edf6e7f4afa43ddeccd6452710bffb5 AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build                 # → /src/web/dist/{app,public}

# 2) Go binary, cross-compiled for the target platform
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/nookd ./cmd/nookd

# 3) Runtime: no shell, no package manager, non-root
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG VERSION=dev
ARG REVISION=unknown
ARG CREATED=unknown
# Empty until the repository has a home; `make image` fills it from the git remote.
ARG SOURCE=""
LABEL org.opencontainers.image.title="Nook" \
      org.opencontainers.image.source="${SOURCE}" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}" \
      org.opencontainers.image.created="${CREATED}"
COPY --from=build /out/nookd /usr/local/bin/nookd
ENV NOOK_DATA_DIR=/data
VOLUME ["/data"]
EXPOSE 8080
USER 65532:65532
HEALTHCHECK --interval=30s --timeout=5s CMD ["/usr/local/bin/nookd", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/nookd"]
CMD ["serve"]
