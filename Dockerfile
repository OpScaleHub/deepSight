# Start from the official Golang image for building the app
FROM golang:1.26 AS builder

WORKDIR /app

# Copy go mod files and download dependencies first so layers cache well.
COPY go.mod go.sum ./
RUN go mod download

# Copy the source code
COPY . .

# Build the Go application. Disable CGO and force Linux target so the binary
# is statically linked and runnable in the lightweight final image.
ENV CGO_ENABLED=0
ENV GOOS=linux
ARG VERSION=dev
ARG COMMIT=
RUN go build -trimpath -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" -o main .

# Create a lightweight image for running
FROM scratch

# Copy the statically-linked binary from the builder stage.
COPY --from=builder /app/main /main

# The app verifies external HTTPS (e.g. its dependency checks), so the scratch
# image needs the system CA bundle.
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt

# HVO runs workloads with runAsNonRoot: the container must declare a numeric
# non-root UID, otherwise the kubelet refuses to start it.
USER 1001:1000

# Expose port
EXPOSE 8080

# Suggested OCI labels so registries (including GHCR) can link the image to the
# source repository and show metadata in the Packages UI. Update values if needed.
LABEL org.opencontainers.image.title="deepSight"
LABEL org.opencontainers.image.description="A tiny uptime & runtime dashboard"
LABEL org.opencontainers.image.url="https://github.com/opscaleHub/deepsight"
LABEL org.opencontainers.image.source="https://github.com/opscalehub/deepsight"
LABEL org.opencontainers.image.licenses="MIT"

# Run the Go binary
ENTRYPOINT ["/main"]
