# Stage 1: Build
FROM golang:1.23-alpine AS builder
WORKDIR /app
COPY . .
RUN go build -o backend backend.go

# Stage 2: Run
FROM alpine:latest
WORKDIR /app
COPY --from=builder /app/backend .
EXPOSE 8081
RUN addgroup -g 3000 appgroup && adduser -D -u 1000 -G appgroup appuser
USER appuser
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD wget --spider -q http://localhost:8081/healthz || exit 1
CMD ["./backend"]
