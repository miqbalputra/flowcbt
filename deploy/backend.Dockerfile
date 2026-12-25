# Build context: backend/ (docker build -f deploy/backend.Dockerfile backend)
# Tag golang:1.27.5-alpine diverifikasi melalui docker manifest inspect;
# sesuaikan bersama backend/go.mod pada setiap upgrade toolchain.
FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
# Jangan COPY seluruh context: data upload, binary lokal, dan file runtime
# tidak diperlukan untuk kompilasi dan tidak boleh masuk ke image.
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -buildvcs=false -o /out/flowcbt-api ./cmd/api && \
    CGO_ENABLED=0 go build -trimpath -buildvcs=false -o /out/flowcbt-worker ./cmd/worker && \
    CGO_ENABLED=0 go build -trimpath -buildvcs=false -o /out/flowcbt-webserve ./cmd/webserve

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata && \
    addgroup -S -g 10001 flowcbt && \
    adduser -S -D -H -u 10001 -G flowcbt flowcbt && \
    mkdir -p /data/uploads /data/backups && \
    chown -R flowcbt:flowcbt /data
COPY --from=build /out/flowcbt-api /usr/local/bin/flowcbt-api
COPY --from=build /out/flowcbt-worker /usr/local/bin/flowcbt-worker
COPY --from=build /out/flowcbt-webserve /usr/local/bin/flowcbt-webserve
# Container perlu listen pada interface internal agar nginx/service lain bisa
# menjangkaunya. Deployment host/systemd tetap memakai 127.0.0.1 secara default.
ENV TZ=Asia/Jakarta \
    HTTP_ADDR=0.0.0.0:8080 \
    UPLOAD_DIR=/data/uploads \
    BACKUP_DIR=/data/backups
USER 10001:10001
EXPOSE 8080
# Readiness menguji ping pool Admin dan App/RLS melalui /readyz.
# /healthz tetap liveness ringan dan sengaja tidak dipakai untuk gate traffic.
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8080/readyz || exit 1
CMD ["flowcbt-api"]
