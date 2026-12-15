# TurismoApp · servicio de monitoreo

Recolecta el consumo de recursos (CPU, memoria, red, disco) y los logs de los contenedores
del proyecto `turismoapp-infra` y los ofrece al panel de administración en
`/api/v1/manage/system/...`. El panel llama a la API de contenido, que reenvía esas rutas a
este servicio por la red interna; solo `ADMINISTRATOR`.

- Lee Docker a través de `docker-socket-proxy` (solo GET), nunca del socket.
- Guarda las muestras y las líneas recientes en su propia base (`turismoapp_monitor`).
- Archiva los logs por contenedor y por hora (`.jsonl.gz`) en el bucket privado
  `turismoapp-logs`.

La guía completa de endpoints, variables y despliegue está en la bóveda de Obsidian
(`Servicios/Monitoreo`). La especificación está en `docs/openapi.yaml` y la colección de Bruno en `docs/bruno/`.

```bash
GOARCH=amd64 go test ./...          # las de integración piden DATABASE_URL (base de pruebas)
docker build --target binaries --output type=local,dest=./salida .
```
