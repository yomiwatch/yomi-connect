# Base images pinned by digest (multi-arch index); Dependabot (docker) updates them.
FROM golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/yomi-connect ./cmd/yomi-connect
RUN mkdir /data

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/yomi-connect /yomi-connect
COPY --from=build --chown=65532:65532 /data /data
ENV YOMI_CONNECT_DB=/data/yomi-connect.db
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/yomi-connect"]
