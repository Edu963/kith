# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev COMMIT=none
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -tags goolm -trimpath -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" \
      -o /out/kith ./cmd/kith && mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.title="kith" \
      org.opencontainers.image.description="Self-hostable team agent for Matrix, powered by Claude" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.source="https://github.com/Edu963/kith"
COPY --from=build /out/kith /usr/local/bin/kith
COPY --from=build --chown=nonroot:nonroot /out/data /data
ENV KITH_CONFIG=/etc/kith/kith.yaml KITH_DATA_DIR=/data
USER nonroot:nonroot
VOLUME ["/data"]
EXPOSE 9090
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s CMD ["/usr/local/bin/kith", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/kith"]
CMD ["run"]
