# Cross-compiled, so building for another architecture needs no emulation
# (https://docs.docker.com/build/building/multi-platform/#cross-compilation).
FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS build
ARG TARGETOS TARGETARCH
# OCI Functions runs every container as this user
# (https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionsrunningasunprivileged.htm).
RUN groupadd --gid 1000 fn && useradd --uid 1000 --gid fn fn
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -X main.version=$VERSION" -o /out/func ./cmd/oci-notifications-ntfy-relay
# The licenses of Go and of the modules ask for their text with every copy of the binary.
# `go mod vendor` copies these files next to the packages (https://go.dev/ref/mod#go-mod-vendor).
RUN go mod vendor -o /tmp/vendor \
    && mkdir -p /out/licenses/go \
    && cp "$(go env GOROOT)/LICENSE" /out/licenses/go/ \
    && cd /tmp/vendor \
    && find . -type f \( -name 'LICENSE*' -o -name 'NOTICE*' -o -name 'COPY*' -o -name 'LEGAL*' -o -name 'THIRD_PARTY*' \) -exec cp --parents -t /out/licenses {} +

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /etc/passwd /etc/group /etc/
WORKDIR /function
COPY --from=build /out/func ./
COPY LICENSE.txt /licenses/
COPY --from=build /out/licenses /licenses
USER fn
ENTRYPOINT ["./func"]
