# syntax=docker/dockerfile:1
# One image with the frontend and backend together: the built UI is embedded in the Go binary.

# ---- 1. build the web UI ----
FROM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# ---- 2. build the Go binary with the UI embedded ----
FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY web/embed.go ./web/embed.go
COPY --from=web /src/web/dist ./web/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/ntfy-manager ./cmd/ntfy-manager

# ---- 3. runtime ----
FROM alpine:3.21
RUN apk add --no-cache ca-certificates && adduser -D -H -u 10001 app
COPY --from=build /out/ntfy-manager /usr/local/bin/ntfy-manager
USER app
# 8080: admin UI and API (keep private). 8081: publish endpoint (expose through your reverse proxy).
EXPOSE 8080 8081
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD wget -qO /dev/null http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["ntfy-manager"]
CMD ["serve"]
