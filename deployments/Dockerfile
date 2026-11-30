# OpenQuasar Server — многоступенчатая сборка (OQ-A22).
FROM golang:1.26-alpine AS build
WORKDIR /src
ENV GOWORK=off

COPY go.mod go.sum ./
COPY . .

RUN go run ./tools/package -check-yass \
    && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.buildVersion=$(cat VERSION 2>/dev/null || echo docker)" \
    -o /out/openquasar-server ./server/cmd/openquasar-server

FROM alpine:3.20
RUN adduser -D -H openquasar
USER openquasar
WORKDIR /data
COPY --from=build /out/openquasar-server /usr/local/bin/openquasar-server
ENV OPENQUASAR_LISTEN="0.0.0.0:8080"
EXPOSE 8080
VOLUME ["/data"]
ENTRYPOINT ["openquasar-server"]
# Смонтируйте конфиг: docker run -v ./my.yaml:/data/config.yaml openquasar -config /data/config.yaml
CMD ["-config", "/data/config.yaml"]
