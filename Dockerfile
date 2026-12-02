# Multi-stage Dockerfile for VigilAgent API Gateway
# Target 'dev' for local development, target 'prod' for production image

FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-w -s" -o /app/vigil-api ./cmd/api \
 && CGO_ENABLED=0 GOOS=linux go build -ldflags="-w -s" -o /app/healthcheck ./cmd/healthcheck \
 && CGO_ENABLED=0 GOOS=linux go build -ldflags="-w -s" -o /app/vigil-migrate ./cmd/migrate

# Production Stage
# alpine:3.23 (May 2025) — newer minor keeps the trivy CI scan (CRITICAL/HIGH)
# clean; the scanner gates production merges on the final image only.
FROM alpine:3.23 AS prod
RUN apk add --no-cache ca-certificates tzdata
WORKDIR /app
COPY --from=builder /app/vigil-api /app/vigil-api
# Health probe binary referenced by HEALTHCHECK below and by the healthcheck
# examples in docs/DEPLOYMENT.md. It dials 127.0.0.1:8080 by default and accepts
# HEALTHCHECK_ADDR to override the address; it takes no CLI arguments.
COPY --from=builder /app/healthcheck /app/healthcheck
# cmd/migrate + the SQL it applies: the production migration path is a
# Kubernetes Job running `vigil-migrate up` (VIGILAGENT_RUN_MIGRATIONS=false),
# so both the binary and the migrations directory have to be in the image.
COPY --from=builder /app/vigil-migrate /app/vigil-migrate
COPY --from=builder /app/migrations /app/migrations
ENV MIGRATIONS_DIR=/app/migrations
EXPOSE 8080
USER nobody
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 \
  CMD ["/app/healthcheck"]
ENTRYPOINT ["/app/vigil-api"]

# Development Stage
FROM golang:1.26-alpine AS dev
WORKDIR /app
COPY . .
EXPOSE 8080
CMD ["go", "run", "./cmd/api"]
