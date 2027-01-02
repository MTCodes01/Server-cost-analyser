FROM golang:1.23-alpine AS builder

WORKDIR /src
COPY go.mod ./
COPY main.go ./
COPY internal ./internal

RUN go mod tidy && CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /cost-tracker .

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata
WORKDIR /app

COPY --from=builder /cost-tracker /app/cost-tracker
COPY templates /app/templates
COPY static /app/static

RUN mkdir -p /app/data

ENV DATA_DIR=/app/data \
    PORT=5050

EXPOSE 5050

ENTRYPOINT ["/app/cost-tracker"]
