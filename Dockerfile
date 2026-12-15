# syntax=docker/dockerfile:1

# Imagen del servicio de monitoreo de TurismoApp.
#
# Recolecta el consumo de recursos y los logs de los contenedores del proyecto a traves de un
# proxy de solo lectura del socket de Docker (docker-socket-proxy) y los ofrece al panel por
# medio del servicio de contenido. No publica puerto hacia fuera.
#
# Binarios incluidos en la imagen (en la raiz):
#   /api          el servicio (comando por defecto)
#   /migrate      aplica las migraciones embebidas:  docker run --rm --env-file .env <imagen> /migrate up
#   /healthcheck  lo usa el HEALTHCHECK del contenedor

# ---- Compilacion ----
FROM golang:1.26-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ENV CGO_ENABLED=0 GOOS=linux
RUN go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api \
 && go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate \
 && go build -trimpath -ldflags="-s -w" -o /out/healthcheck ./cmd/healthcheck

# ---- Exportacion de binarios ----
# Solo los ejecutables, para el repositorio de infraestructura:
#   docker build --target binaries --output type=local,dest=./salida .
FROM scratch AS binaries
COPY --from=build /out/ /

# ---- Imagen final ----
FROM gcr.io/distroless/static-debian12:nonroot

LABEL org.opencontainers.image.title="turismoapp-monitor" \
      org.opencontainers.image.description="Servicio de monitoreo de TurismoApp: consumo de recursos y logs de los contenedores" \
      org.opencontainers.image.source="https://github.com/AlexCream/go-monitoring-service"

COPY --from=build /out/ /

ENV PORT=50312
EXPOSE 50312

USER nonroot:nonroot

HEALTHCHECK --interval=15s --timeout=5s --start-period=20s --retries=3 \
  CMD ["/healthcheck"]

CMD ["/api"]
