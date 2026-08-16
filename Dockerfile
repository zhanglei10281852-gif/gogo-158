# syntax=docker/dockerfile:1

# Build stage: compile a static binary for the target architecture. The
# builder runs on the build platform and cross-compiles via TARGETOS/TARGETARCH
# so the same Dockerfile produces amd64 and arm64 images.
FROM --platform=$BUILDPLATFORM golang:1.26 AS builder
WORKDIR /src

COPY go.mod ./
RUN go mod download

COPY . .

ARG TARGETOS=linux
ARG TARGETARCH=amd64
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server

# Runtime stage: distroless static image carries only the binary and a
# non-root user, keeping the final image minimal.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/server /server
EXPOSE 52047
USER nonroot:nonroot
ENTRYPOINT ["/server"]
