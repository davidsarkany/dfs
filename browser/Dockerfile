# The browser tests with the program that they test, see scripts/browser-tests.sh. It is never
# published.
FROM golang:1.27.5-bookworm AS build
WORKDIR /src
COPY . .
# The caches stay in Docker, for the next time.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -o /out/dfs ./cmd/dfs

# The same version as in package.json and .github/workflows/ci.yml: the browsers belong to it.
FROM mcr.microsoft.com/playwright:v1.66.1-noble
WORKDIR /browser
COPY browser/package.json browser/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY --from=build /out/dfs /usr/local/bin/dfs
COPY browser/ ./
ENV DFS_PROGRAM=/usr/local/bin/dfs
ENTRYPOINT ["npx", "playwright", "test"]
