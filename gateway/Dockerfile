FROM golang:1.27.4-alpine AS build
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=$GOPROXY
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 go build -trimpath -o /out/relay-gateway .

FROM alpine:3.23
RUN apk add --no-cache ca-certificates && addgroup -g 10001 relay && adduser -D -u 10001 -G relay relay && mkdir -p /data && chown relay:relay /data
COPY --from=build /out/relay-gateway /usr/local/bin/relay-gateway
COPY third_party/bifrost/ /usr/share/licenses/relay-gateway/bifrost/
ENV GATEWAY_DB=/data/gateway.db
USER relay
EXPOSE 8081 8090
ENTRYPOINT ["/usr/local/bin/relay-gateway"]
