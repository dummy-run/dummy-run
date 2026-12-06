# syntax=docker/dockerfile:1
# golang:1.27.1-alpine, published 2026-09-21
FROM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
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
