ARG MODULE=github.com/ofstudio/twux
ARG VERSION=latest

FROM golang:1.26-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go test ./...
ARG MODULE
ARG VERSION
RUN go build -trimpath \
      -ldflags "-s -w -X ${MODULE}/internal/config.version=${VERSION}" \
      -o /build/twux ./cmd/twux

FROM alpine:3.25
LABEL org.opencontainers.image.source='https://github.com/ofstudio/twux'
LABEL org.opencontainers.image.description='Twitch to VK live restreaming web app'
LABEL org.opencontainers.image.licenses='MIT'
RUN apk add --no-cache streamlink ffmpeg
COPY --from=builder /build/twux /
EXPOSE 8080
VOLUME ["/data"]
ENV DB_FILEPATH=/data/twux.db
CMD ["/twux"]
