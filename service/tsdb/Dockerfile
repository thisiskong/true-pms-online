# syntax=docker/dockerfile:1
# tsdb service image. Build from service/tsdb:  docker build -t pms/tsdb:dev .
# Config comes only from environment variables (see .env.example); no .env is baked in.
# The image holds one static binary: `tsdb` serves, `tsdb migrate` applies the embedded sql/*.sql.

# --- build ------------------------------------------------------------------------------------------
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY sql ./sql
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags '-s -w' -o /out/tsdb ./cmd/tsdb

# --- runtime ----------------------------------------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/tsdb /tsdb
ENV TSDB_LISTEN=:8080
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=5s --start-period=10s --retries=4 CMD ["/tsdb", "healthcheck"]
ENTRYPOINT ["/tsdb"]
CMD ["serve"]
