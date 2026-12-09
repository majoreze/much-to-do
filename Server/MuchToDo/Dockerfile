
# Stage 1: Build the Go application
FROM golang:1.25.1-alpine AS builder

WORKDIR /app

# Copy dependency definitions first for better build caching
COPY go.mod go.sum ./

# Download Go dependencies
RUN go mod download

# Copy the application source code
COPY . .

# Compile the application for Linux
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /app/server ./cmd/api

# Stage 2: Create a lightweight runtime image
FROM alpine:3.22

WORKDIR /app

# Install trusted CA certificates for HTTPS connections
RUN apk add --no-cache ca-certificates

# Configure a writable home directory for the non-root user
ENV HOME=/tmp

# Copy only the compiled application
COPY --from=builder --chown=65534:65534 /app/server ./server

# Run as a non-root user
USER 65534:65534

# Application listens on port 8080
EXPOSE 8080

# Start the API
ENTRYPOINT ["./server"]
