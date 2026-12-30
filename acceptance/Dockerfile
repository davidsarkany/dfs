# The client of the acceptance test, see scripts/acceptance.sh. It is never published.
FROM golang:1.27.5-bookworm AS build
WORKDIR /src
COPY *.go ./
RUN go mod init acceptance && CGO_ENABLED=0 go build -o /out/acceptance . && mkdir /out/certs

FROM scratch
COPY --from=build /out/acceptance /acceptance
# A new volume takes over the owner of this directory.
COPY --from=build --chown=65532:65532 /out/certs /certs
USER 65532:65532
ENTRYPOINT ["/acceptance"]
