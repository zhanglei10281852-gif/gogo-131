# syntax=docker/dockerfile:1

# Build stage: Go 1.26 toolchain (pinned, never latest).
FROM golang:1.26-bookworm AS build
WORKDIR /src

COPY go.mod ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build \
      -trimpath \
      -ldflags='-s -w' \
      -o /out/reefer-scheduler ./cmd/server

# Runtime stage: minimal static image, amd64 + arm64 via buildx.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/reefer-scheduler /reefer-scheduler
EXPOSE 52334
USER nonroot:nonroot
ENTRYPOINT ["/reefer-scheduler"]
