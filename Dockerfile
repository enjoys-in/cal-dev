# ------------------------------------------
# Build stage
# ------------------------------------------
FROM golang:1.25-alpine AS builder

RUN apk add --no-cache git ca-certificates tzdata

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -ldflags="-w -s" -o /caldev ./cmd/server \
 && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -ldflags="-w -s" -o /caldev-token ./cmd/token

# ------------------------------------------
# Runtime stage
# ------------------------------------------
FROM alpine:3.19

RUN apk add --no-cache ca-certificates tzdata

WORKDIR /app

COPY --from=builder /caldev /app/caldev
COPY --from=builder /caldev-token /app/caldev-token
COPY --from=builder /app/migrations /app/migrations

EXPOSE 8443

ENTRYPOINT ["/app/caldev"]
