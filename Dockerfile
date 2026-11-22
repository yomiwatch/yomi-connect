FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/yomi-connect ./cmd/yomi-connect
RUN mkdir /data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/yomi-connect /yomi-connect
COPY --from=build --chown=65532:65532 /data /data
ENV YOMI_CONNECT_DB=/data/yomi-connect.db
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/yomi-connect"]
