# syntax=docker/dockerfile:1
FROM golang:1.25-bookworm AS builder

WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download

COPY . .
ENV CGO_ENABLED=1
RUN go build -ldflags="-s -w" -o /out/doc_bot_web ./cmd/doc_bot_web

FROM debian:bookworm-slim AS runtime
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    tzdata \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app
COPY --from=builder /out/doc_bot_web /app/doc_bot_web

EXPOSE 8080
CMD ["/app/doc_bot_web"]
