# syntax=docker/dockerfile:1
# golang:1.27.5-alpine, published 2026-12-17
FROM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /inkwell .

FROM scratch
COPY --from=build /inkwell /inkwell
USER 65534:65534
EXPOSE 8080
ENTRYPOINT ["/inkwell"]
