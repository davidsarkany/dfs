# The compiler always runs on the machine that builds, also for another architecture.
FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags="-s -w -X main.version=$VERSION" -o /out/dfs ./cmd/dfs && mkdir /out/data

FROM scratch
LABEL org.opencontainers.image.source=https://github.com/davidsarkany/dfs \
    org.opencontainers.image.licenses=AGPL-3.0-only
COPY LICENSE THIRD_PARTY_NOTICES /
COPY --from=build /out/dfs /dfs
# A new named volume takes over the owner of this directory.
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
WORKDIR /data
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=6s --start-period=10s CMD ["/dfs", "health"]
ENTRYPOINT ["/dfs"]
