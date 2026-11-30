FROM golang:1.27.4-alpine3.24@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS builder

ARG MINIO_VERSION

RUN CGO_ENABLED=0 go install -trimpath -ldflags "-s -w" "github.com/minio/minio@${MINIO_VERSION}"

FROM alpine:3.24

COPY --from=builder /go/bin/minio /usr/local/bin/minio

ENTRYPOINT ["/usr/local/bin/minio"]
CMD ["server", "/data"]
