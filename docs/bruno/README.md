# Colección de Bruno

Pruebas del servicio de monitoreo: las 7 operaciones de `docs/openapi.yaml` (estado general,
consumo de un contenedor, PostgreSQL, Redis, consulta de logs, archivos de log y su descarga) y
16 casos de error (401, 403, 404, 400 con su código estable y uno de paginación acotada que responde 200). Todas son de solo lectura.

## Uso

1. Instala [Bruno](https://www.usebruno.com/) y abre esta carpeta (`docs/bruno`) con
   **Open Collection**.
2. Levanta la infraestructura, identidad, contenido y monitoreo (ver el [readme](../../README.md)).
3. Elige el entorno y llena las variables (abajo).
4. Ejecuta toda la colección con **Run**, o las peticiones una por una.

### Entornos

| Entorno | `baseUrl` | Cuándo |
|---|---|---|
| `local` | `http://localhost:50312/api/v1/manage/system` | Directo al servicio de monitoreo (puerto interno 50312) |
| `local-via-contenido` | `http://localhost:50311/api/v1/manage/system` | A través de la API de contenido, como llama el panel |

El monitoreo solo publica su puerto en la red interna; si tu compose no lo expone en el equipo,
usa `local-via-contenido`.

### Desde la terminal

```bash
cd docs/bruno
npx @usebruno/cli run -r --env local \
  --env-var adminToken=<access_token> --env-var nonAdminToken=<access_token>
```

## Variables

Los tokens **no se guardan en la colección**: se pegan a mano en el entorno (son variables secretas)
o con `--env-var`.

| Variable | Qué poner |
|---|---|
| `adminToken` | `access_token` de un usuario `ADMINISTRATOR` (dura 15 minutos) |
| `nonAdminToken` | `access_token` de una cuenta sin ese rol, p. ej. un `TOURIST` (solo lo usa `Sin rol ADMINISTRATOR`) |
| `containerName` | Servicio de compose a consultar (por defecto `content`) |

El token se obtiene con `POST /api/v1/auth/login` de identidad (ver la colección de identidad).
`nextBeforeId` y `logFileId` se rellenan solos con las respuestas de los logs.

## Qué cubre cada carpeta

| Carpeta | Qué prueba |
|---|---|
| `1 - Recursos` | Estado general, consumo de un contenedor, PostgreSQL y Redis |
| `2 - Registros` | Logs recientes (con paginación por `before_id`), archivos archivados y su descarga |
| `3 - Errores` | Sin token, token inválido, sin rol, contenedor o archivo inexistente y parámetros inválidos |

## Notas

- `Consultar logs - pagina siguiente` y `Descargar un archivo de log` dependen de que haya más de
  20 líneas y al menos un archivo archivado (se genera uno por hora completa); en un entorno recién
  levantado pueden fallar sin que haya un error.
- Las respuestas de datos reales (contenedores, memoria) dependen de lo que corra en tu equipo.
