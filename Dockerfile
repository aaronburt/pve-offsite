FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/pve-offsite ./cmd/pve-offsite

FROM ghcr.io/rclone/rclone:1.76.1 AS rclone

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/pve-offsite /usr/local/bin/pve-offsite
COPY --from=rclone /usr/local/bin/rclone /usr/local/bin/rclone
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/pve-offsite"]
