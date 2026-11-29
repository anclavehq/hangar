FROM golang:1.25.14-alpine3.24@sha256:1ae0735f00daffa3aaf1363a5184c0d2dc55c78e3db4ec70241cdac97bf84b59 AS builder

ARG MINIO_VERSION

RUN CGO_ENABLED=0 go install -trimpath -ldflags "-s -w" "github.com/minio/minio@${MINIO_VERSION}"

FROM alpine:3.24

COPY --from=builder /go/bin/minio /usr/local/bin/minio

ENTRYPOINT ["/usr/local/bin/minio"]
CMD ["server", "/data"]
