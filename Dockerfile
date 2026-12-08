# clidj = static Go daemon + the official Liquidsoap image (its audio engine).
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go engine.liq ./
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /clidj .

FROM savonet/liquidsoap:v2.4.7
COPY --from=build /clidj /usr/local/bin/clidj
USER root
# 1777: also works under any other uid (compose `user:`, PUID/PGID in the stack). The image's private
# script cache (.cache, 0700) is replaced by an empty shared one; the stdlib cache beside it stays.
RUN mkdir -p /data /run/clidj /var/cache/liquidsoap/.cache.new/liquidsoap \
 && chown liquidsoap:liquidsoap /data /run/clidj \
 && rm -rf /var/cache/liquidsoap/.cache && mv /var/cache/liquidsoap/.cache.new /var/cache/liquidsoap/.cache \
 && chmod 1777 /data /run/clidj /var/cache/liquidsoap /var/cache/liquidsoap/.cache /var/cache/liquidsoap/.cache/liquidsoap
USER liquidsoap
ENV CLIDJ_CONFIG=/data/clidj.toml CLIDJ_SOCKET=/run/clidj/clidj.sock HOME=/var/cache/liquidsoap
VOLUME ["/data"]
EXPOSE 8005
ENTRYPOINT ["clidj"]
CMD ["daemon"]
