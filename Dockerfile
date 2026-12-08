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
RUN mkdir -p /data /run/clidj && chown liquidsoap:liquidsoap /data /run/clidj
USER liquidsoap
ENV CLIDJ_CONFIG=/data/clidj.toml CLIDJ_SOCKET=/run/clidj/clidj.sock
VOLUME ["/data"]
EXPOSE 8005
ENTRYPOINT ["clidj"]
CMD ["daemon"]
