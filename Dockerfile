FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine3.24@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS builder

ARG VERSION=docker
ARG TARGETOS
ARG TARGETARCH

RUN apk add --no-cache ca-certificates && \
    mkdir -p /rootfs/etc/ssl/certs /rootfs/tmp /rootfs/data && \
    cp /etc/ssl/certs/ca-certificates.crt /rootfs/etc/ssl/certs/ca-certificates.crt && \
    chmod 1777 /rootfs/tmp && \
    chown 10001:10001 /rootfs/data

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build \
    -trimpath \
    -tags urfave_cli_no_docs \
    -ldflags="-s -w -X github.com/anclavehq/hangar/internal/version.stamped=${VERSION}" \
    -o /out/hangar .

FROM scratch

COPY --from=builder /rootfs/ /
COPY --from=builder /out/hangar /usr/local/bin/hangar

USER 10001:10001
WORKDIR /data

# The admin API listens on all interfaces of the container's own network namespace only;
# publish it on the host loopback (-p 127.0.0.1:8080:8080).
ENV HANGAR_DATA_DIRECTORY=/data \
    HANGAR_API_BIND_ADDR=0.0.0.0:8080

EXPOSE 8080 9000

VOLUME ["/data"]

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD ["/usr/local/bin/hangar","healthcheck","-c","/data/config.toml"]

ENTRYPOINT ["/usr/local/bin/hangar"]
CMD ["server","-c","/data/config.toml"]
