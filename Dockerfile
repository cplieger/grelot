# check=error=true
FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
ENV GOTOOLCHAIN=auto

ARG BUILD_VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY cmd/grelotd/ cmd/grelotd/
COPY docs/ docs/
COPY internal/ internal/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${BUILD_VERSION}" -o /grelotd ./cmd/grelotd
COPY LICENSE NOTICE ./
COPY scripts/collect-licenses.sh scripts/
RUN --mount=type=cache,target=/go/pkg/mod \
    sh scripts/collect-licenses.sh --name grelot ./cmd/grelotd

# The CA bundle below is Mozilla's certificate list, whose license (MPL-2.0)
# wants its text and the address of its source beside it.
RUN apk add --no-cache spdx-licenses-text \
    && version=$(apk info -ev ca-certificates-bundle) \
    && version=${version#ca-certificates-bundle-} \
    && version=${version%-r*} \
    && case "$version" in '' | *[!0-9]*) echo "no version in: $version" >&2; exit 1 ;; esac \
    && dir=/out/usr/share/licenses/ca-certificates \
    && mkdir "$dir" \
    && cp /usr/share/spdx/text/MPL-2.0.txt "$dir/LICENSE" \
    && printf '/etc/ssl/certs/ca-certificates.crt is under the Mozilla Public License 2.0.\nSource: https://gitlab.alpinelinux.org/alpine/ca-certificates/-/tree/%s\n' \
      "$version" >"$dir/SOURCE"

# The store's directory for the scratch stage, owned by the runtime user.
RUN mkdir -p /outfs/data

FROM scratch

# CA bundle for a provider door that pushes over https.
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder --chown=65532:65532 --chmod=700 /outfs/data /data
COPY --from=builder --chmod=755 /grelotd /grelotd
COPY --from=builder /out/usr/share/licenses /usr/share/licenses

USER 65532:65532
VOLUME /data
EXPOSE 29251 29252
# `grelotd health` GETs /healthz at OPS_LISTEN_ADDR and gives up at 5 s with its
# reason, so the timeout sits above that budget and Docker never cuts it first.
HEALTHCHECK --interval=30s --timeout=10s --retries=3 --start-period=15s \
    CMD ["/grelotd", "health"]
ENTRYPOINT ["/grelotd"]
CMD ["serve"]
