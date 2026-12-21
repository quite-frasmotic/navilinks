# The Go build runs on the build machine's platform and cross-compiles for the target,
# so multi-platform builds do not compile under emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /navilinks ./cmd/navilinks

FROM alpine:3
# yt-dlp needs a JavaScript runtime for YouTube; QuickJS is by far the smallest.
RUN apk add --no-cache ffmpeg yt-dlp yt-dlp-ejs-rt-quickjs \
 && mkdir -p /data/fxdrome /data/grabsong \
 && chown -R 1000:1000 /data
COPY --from=build /navilinks /usr/local/bin/navilinks
USER 1000:1000
EXPOSE 3000 3001
HEALTHCHECK --interval=30s --timeout=5s CMD ["navilinks", "--healthcheck"]
CMD ["navilinks"]
