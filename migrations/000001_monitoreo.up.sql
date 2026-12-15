-- Monitoreo de los contenedores de TurismoApp: consumo de recursos y registros (logs).
--
-- Los contenedores se identifican por su servicio de docker compose (postgres, redis,
-- storage, identity, content, monitor...), no por su id: el id cambia cada vez que se
-- recrea el contenedor y el historial debe continuar.

-- Muestras periodicas de consumo de cada contenedor (MONITOR_SAMPLE_INTERVAL).
-- Las tasas (bytes por segundo) se calculan contra la muestra anterior; la primera
-- muestra tras arrancar el monitor o recrear el contenedor no las tiene.
CREATE TABLE container_samples (
    container VARCHAR(64) NOT NULL,
    sampled_at TIMESTAMPTZ NOT NULL,

    cpu_percent DOUBLE PRECISION NOT NULL,
    memory_bytes BIGINT NOT NULL,
    memory_limit_bytes BIGINT NOT NULL,
    pids INT NOT NULL,

    net_rx_bps DOUBLE PRECISION NULL,
    net_tx_bps DOUBLE PRECISION NULL,
    block_read_bps DOUBLE PRECISION NULL,
    block_write_bps DOUBLE PRECISION NULL,

    PRIMARY KEY (container, sampled_at)
);

CREATE INDEX idx_samples_time ON container_samples (sampled_at);

-- Lineas de log recientes, para consultarlas y filtrarlas desde el panel. Se conservan
-- MONITOR_LOG_DB_RETENTION; lo anterior queda solo en los archivos.
CREATE TABLE log_lines (
    id BIGSERIAL PRIMARY KEY,
    container VARCHAR(64) NOT NULL,
    logged_at TIMESTAMPTZ NOT NULL,
    stream VARCHAR(6) NOT NULL,
    level VARCHAR(7) NOT NULL,
    message TEXT NOT NULL,

    CONSTRAINT chk_log_stream CHECK (stream IN ('stdout', 'stderr')),
    CONSTRAINT chk_log_level CHECK (level IN ('error', 'warn', 'info', 'debug', 'unknown'))
);

CREATE INDEX idx_log_lines_container_time ON log_lines (container, logged_at DESC, id DESC);
CREATE INDEX idx_log_lines_time ON log_lines (logged_at);

-- Hasta donde se leyeron los logs de cada contenedor, para no repetir lineas.
CREATE TABLE log_cursors (
    container VARCHAR(64) PRIMARY KEY,
    last_logged_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Archivos de log archivados en el almacenamiento de objetos: uno por contenedor y por
-- hora, en JSON Lines comprimido con gzip. Se conservan MONITOR_LOG_FILE_RETENTION.
CREATE TABLE log_files (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    container VARCHAR(64) NOT NULL,
    period_start TIMESTAMPTZ NOT NULL,
    period_end TIMESTAMPTZ NOT NULL,
    lines INT NOT NULL,
    size_bytes BIGINT NOT NULL,
    object_key TEXT NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT uq_log_files_period UNIQUE (container, period_start)
);

CREATE INDEX idx_log_files_time ON log_files (period_start);
