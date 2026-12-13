# Sijill container image: the static sijill binary on a distroless base,
# running `sijill serve` as a non-root user with the store in /data.
#
#   docker run -d -v sijill-data:/data \
#     -p 127.0.0.1:8787:8787 -p 127.0.0.1:8788:8788 \
#     -e SIJILL_PROXY_UPSTREAM=http://host.docker.internal:8080/v1 \
#     --add-host host.docker.internal:host-gateway ghcr.io/mahmouddolah/sijill
#
# Inside the container both listeners bind 0.0.0.0, so publish the ports
# on 127.0.0.1 only (as above): the admin port can write to and redact the
# log. See docs/local-llm.md.

# Cross-compile on the build machine's platform: no cgo, so no emulation.
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -buildvcs=false \
      -ldflags "-s -w -buildid= -X github.com/MahmoudDolah/sijill.Version=${VERSION}" \
      -o /out/sijill ./cmd/sijill \
 && mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/sijill /usr/local/bin/sijill
# A new named volume copies this directory's owner, so the non-root user can write the store.
COPY --from=build --chown=65532:65532 /out/data /data
ENV SIJILL_STORE_PATH=/data/sijill.db \
    SIJILL_PROXY_LISTEN=0.0.0.0:8787 \
    SIJILL_ADMIN_LISTEN=0.0.0.0:8788
VOLUME /data
EXPOSE 8787 8788
USER nonroot
ENTRYPOINT ["/usr/local/bin/sijill"]
CMD ["serve"]
