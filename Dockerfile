# syntax=docker/dockerfile:1

ARG GO_VERSION=1.26.2

FROM golang:${GO_VERSION}-alpine AS build

ARG TARGETOS
ARG TARGETARCH

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
COPY pkg ./pkg

RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath -ldflags="-s -w" -o /out/holgut ./cmd/holgut

FROM alpine:3.22

RUN addgroup -S holgut && adduser -S -G holgut holgut

COPY --from=build /out/holgut /usr/local/bin/holgut

USER holgut

ENTRYPOINT ["holgut"]
