# Minimal deployment image for prebuilt static Linux binaries.
# Build prerequisites outside this image:
#   (cd web && npm ci --ignore-scripts --no-audit --no-fund && npm run build)
#   mkdir -p bin
#   CGO_ENABLED=0 GOOS=linux go build -trimpath -o bin/server ./cmd/server
#   CGO_ENABLED=0 GOOS=linux go build -trimpath -o bin/worker ./cmd/worker
# Optional pdftotext-based PDF library indexing is not included.
FROM debian:12.11-slim

ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --system --gid 10001 ledger \
    && useradd --system --uid 10001 --gid ledger --no-create-home --shell /usr/sbin/nologin ledger

WORKDIR /opt/gm-ledger
COPY --chown=root:root --chmod=0555 bin/server /opt/gm-ledger/server
COPY --chown=root:root --chmod=0555 bin/worker /opt/gm-ledger/worker

USER 10001:10001
CMD ["/opt/gm-ledger/server", "serve"]
