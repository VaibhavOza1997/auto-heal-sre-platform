# ---------- Build stage ----------
FROM golang:1.24 AS build
WORKDIR /src

# 1) Copy mod files first for dependency layer caching
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

# 2) Copy the rest of the source
COPY . .

# 3) Build a static binary (fast, tiny, distroless-friendly)
ENV CGO_ENABLED=0 GOOS=linux GOARCH=amd64
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="-s -w" -o server main.go

# ---------- Runtime stage ----------
FROM gcr.io/distroless/base-debian12
WORKDIR /
COPY --from=build /src/server /server

# App listens on 8080 by default (PORT env is optional)
EXPOSE 8080
USER 65532:65532
ENTRYPOINT ["/server"]
