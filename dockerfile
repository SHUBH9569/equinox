# Stage 1: Build
FROM golang:1.23-alpine AS builder
WORKDIR /app
COPY . .
RUN go build -o loadbalancer main.go

# Stage 2: Run
FROM alpine:latest
WORKDIR /app
COPY --from=builder /app/loadbalancer .
EXPOSE 8083
RUN addgroup -g 3000 appgroup && adduser -D -u 1000 -G appgroup appuser
USER appuser
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD wget --spider -q http://localhost:8083/healthz || exit 1
CMD ["./loadbalancer"]
