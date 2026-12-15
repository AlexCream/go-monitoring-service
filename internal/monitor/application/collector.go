package application

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/AlexCream/go-monitoring-service/internal/docker"
)

// CollectorConfig son los intervalos y la retencion de la recoleccion.
type CollectorConfig struct {
	SampleInterval  time.Duration
	LogInterval     time.Duration
	ArchiveInterval time.Duration

	MetricsRetention time.Duration
	// LogDBRetention es cuanto se conservan las lineas en la base para consultarlas.
	LogDBRetention time.Duration
	// LogFileRetention es cuanto se conservan los archivos de log.
	LogFileRetention time.Duration

	// MaxLinesPerPull acota las lineas que se leen de un contenedor en cada pasada.
	MaxLinesPerPull int
	// InitialLogWindow es desde cuando se leen los logs de un contenedor la primera vez.
	InitialLogWindow time.Duration
}

func (c CollectorConfig) withDefaults() CollectorConfig {
	defaults := CollectorConfig{
		SampleInterval:   30 * time.Second,
		LogInterval:      15 * time.Second,
		ArchiveInterval:  5 * time.Minute,
		MetricsRetention: 30 * 24 * time.Hour,
		LogDBRetention:   7 * 24 * time.Hour,
		LogFileRetention: 90 * 24 * time.Hour,
		MaxLinesPerPull:  5000,
		InitialLogWindow: time.Hour,
	}

	if c.SampleInterval <= 0 {
		c.SampleInterval = defaults.SampleInterval
	}

	if c.LogInterval <= 0 {
		c.LogInterval = defaults.LogInterval
	}

	if c.ArchiveInterval <= 0 {
		c.ArchiveInterval = defaults.ArchiveInterval
	}

	if c.MetricsRetention <= 0 {
		c.MetricsRetention = defaults.MetricsRetention
	}

	if c.LogDBRetention <= 0 {
		c.LogDBRetention = defaults.LogDBRetention
	}

	if c.LogFileRetention <= 0 {
		c.LogFileRetention = defaults.LogFileRetention
	}

	if c.MaxLinesPerPull <= 0 {
		c.MaxLinesPerPull = defaults.MaxLinesPerPull
	}

	if c.InitialLogWindow <= 0 {
		c.InitialLogWindow = defaults.InitialLogWindow
	}

	return c
}

// Collector recolecta y guarda el consumo y los logs. Se ejecuta una sola instancia.
type Collector struct {
	docker Docker
	repo   Repository
	store  ObjectStore
	config CollectorConfig
	now    func() time.Time

	mu sync.Mutex
	// previous es la ultima lectura de cada contenedor (por id), para calcular tasas.
	previous map[string]*docker.Usage
}

// NewCollector crea el recolector.
func NewCollector(dockerAPI Docker, repo Repository, store ObjectStore, config CollectorConfig) *Collector {
	return &Collector{
		docker:   dockerAPI,
		repo:     repo,
		store:    store,
		config:   config.withDefaults(),
		now:      time.Now,
		previous: map[string]*docker.Usage{},
	}
}

// Run recolecta hasta que se cancela ctx. Cada tarea tiene su intervalo; un fallo se
// registra en el log y se reintenta en la siguiente vuelta.
func (c *Collector) Run(ctx context.Context) {
	var wg sync.WaitGroup

	every := func(name string, interval time.Duration, task func(context.Context) error) {
		wg.Add(1)

		go func() {
			defer wg.Done()

			ticker := time.NewTicker(interval)
			defer ticker.Stop()

			for {
				if err := task(ctx); err != nil && ctx.Err() == nil {
					slog.WarnContext(ctx, "monitor task failed", "task", name, "error", err)
				}

				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	}

	every("samples", c.config.SampleInterval, c.CollectSamples)
	every("logs", c.config.LogInterval, c.CollectLogs)
	every("archive", c.config.ArchiveInterval, c.ArchiveLogs)
	every("retention", time.Hour, c.ApplyRetention)

	wg.Wait()
}

// CollectSamples toma una muestra de consumo de cada contenedor en marcha.
func (c *Collector) CollectSamples(ctx context.Context) error {
	containers, err := c.docker.Containers(ctx)
	if err != nil {
		return err
	}

	var samples []Sample

	seen := map[string]bool{}

	for _, container := range containers {
		if container.State != "running" {
			continue
		}

		seen[container.ID] = true

		usage, err := c.docker.Stats(ctx, container.ID)
		if err != nil {
			if !errors.Is(err, docker.ErrNotFound) {
				slog.WarnContext(ctx, "container stats", "container", container.Service, "error", err)
			}

			continue
		}

		samples = append(samples, c.sample(container, usage))
	}

	c.mu.Lock()
	for id := range c.previous {
		if !seen[id] {
			delete(c.previous, id)
		}
	}
	c.mu.Unlock()

	if len(samples) == 0 {
		return nil
	}

	return c.repo.InsertSamples(ctx, samples)
}

// sample arma la muestra y calcula las tasas contra la lectura anterior del mismo
// contenedor. Un contador que baja (el contenedor se reinicio) no da tasa.
func (c *Collector) sample(container docker.Container, usage *docker.Usage) Sample {
	sampledAt := usage.Read
	if sampledAt.IsZero() || sampledAt.Year() < 2000 {
		sampledAt = c.now()
	}

	sample := Sample{
		Container:   container.Service,
		SampledAt:   sampledAt.UTC().Truncate(time.Millisecond),
		CPUPercent:  usage.CPUPercent,
		MemoryBytes: usage.MemoryBytes,
		MemoryLimit: usage.MemoryLimit,
		PIDs:        usage.PIDs,
	}

	c.mu.Lock()
	previous := c.previous[container.ID]
	c.previous[container.ID] = usage
	c.mu.Unlock()

	if previous == nil {
		return sample
	}

	seconds := usage.Read.Sub(previous.Read).Seconds()
	if seconds <= 0 {
		return sample
	}

	rate := func(current, before int64) *float64 {
		if current < before {
			return nil
		}

		value := float64(current-before) / seconds

		return &value
	}

	sample.NetRxBps = rate(usage.NetRx, previous.NetRx)
	sample.NetTxBps = rate(usage.NetTx, previous.NetTx)
	sample.BlockReadBps = rate(usage.BlockRead, previous.BlockRead)
	sample.BlockWriteBps = rate(usage.BlockWrite, previous.BlockWrite)

	return sample
}

// CollectLogs copia a la base las lineas nuevas de cada contenedor.
func (c *Collector) CollectLogs(ctx context.Context) error {
	containers, err := c.docker.Containers(ctx)
	if err != nil {
		return err
	}

	cursors, err := c.repo.LogCursors(ctx)
	if err != nil {
		return err
	}

	for _, container := range containers {
		if err := c.collectContainerLogs(ctx, container, cursors[container.Service]); err != nil {
			slog.WarnContext(ctx, "container logs", "container", container.Service, "error", err)
		}
	}

	return nil
}

func (c *Collector) collectContainerLogs(ctx context.Context, container docker.Container, cursor time.Time) error {
	details, err := c.docker.Inspect(ctx, container.ID)
	if err != nil {
		if errors.Is(err, docker.ErrNotFound) {
			return nil
		}

		return err
	}

	since := cursor
	if since.IsZero() {
		since = c.now().Add(-c.config.InitialLogWindow)
	}

	entries, err := c.docker.Logs(ctx, container.ID, since, c.config.MaxLinesPerPull, details.TTY)
	if err != nil {
		if errors.Is(err, docker.ErrNotFound) {
			return nil
		}

		return err
	}

	lines := make([]LogLine, 0, len(entries))
	last := cursor

	for _, entry := range entries {
		// Docker da nanosegundos y PostgreSQL guarda microsegundos: se compara (y se guarda) a
		// microsegundos para que el cursor leido de la base reconozca la ultima linea guardada.
		at := entry.Time.UTC().Truncate(time.Microsecond)

		// Docker incluye la linea del instante "since": las ya guardadas se descartan.
		if !cursor.IsZero() && !at.After(cursor) {
			continue
		}

		lines = append(lines, LogLine{
			Container: container.Service,
			LoggedAt:  at,
			Stream:    entry.Stream,
			Level:     DetectLevel(entry.Message),
			Message:   entry.Message,
		})

		if at.After(last) {
			last = at
		}
	}

	if len(lines) == 0 {
		return nil
	}

	return c.repo.InsertLogs(ctx, container.Service, lines, last.UTC())
}

// archiveGrace es el margen tras el fin de una hora antes de archivarla, para que lleguen
// las ultimas lineas de esa hora.
const archiveGrace = 2 * time.Minute

// ArchiveLogs escribe un archivo por cada hora completa de logs que aun no se archiva.
func (c *Collector) ArchiveLogs(ctx context.Context) error {
	pending, err := c.repo.PendingHours(ctx, c.now().Add(-archiveGrace-c.config.LogInterval), 50)
	if err != nil {
		return err
	}

	for _, hour := range pending {
		if err := c.archiveHour(ctx, hour); err != nil {
			return err
		}
	}

	return nil
}

type archivedLine struct {
	Time    time.Time `json:"time"`
	Stream  string    `json:"stream"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
}

func (c *Collector) archiveHour(ctx context.Context, hour PendingHour) error {
	lines, err := c.repo.HourLines(ctx, hour.Container, hour.Start)
	if err != nil || len(lines) == 0 {
		return err
	}

	var buffer bytes.Buffer

	writer := gzip.NewWriter(&buffer)
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)

	for _, line := range lines {
		if err := encoder.Encode(archivedLine{line.LoggedAt, line.Stream, line.Level, line.Message}); err != nil {
			return err
		}
	}

	if err := writer.Close(); err != nil {
		return err
	}

	start := hour.Start.UTC()

	file := LogFile{
		Container:   hour.Container,
		PeriodStart: start,
		PeriodEnd:   start.Add(time.Hour),
		Lines:       len(lines),
		SizeBytes:   int64(buffer.Len()),
	}

	file.ObjectKey = hour.Container + "/" + start.Format("2006/01/02") + "/" + file.FileName()

	if err := c.store.Put(ctx, file.ObjectKey, "application/gzip", bytes.NewReader(buffer.Bytes()), int64(buffer.Len())); err != nil {
		return err
	}

	return c.repo.InsertLogFile(ctx, file)
}

// ApplyRetention borra las muestras, las lineas y los archivos vencidos.
func (c *Collector) ApplyRetention(ctx context.Context) error {
	now := c.now()

	if _, _, err := c.repo.Purge(ctx, now.Add(-c.config.MetricsRetention), now.Add(-c.config.LogDBRetention)); err != nil {
		return err
	}

	for {
		files, err := c.repo.ExpiredLogFiles(ctx, now.Add(-c.config.LogFileRetention), 100)
		if err != nil || len(files) == 0 {
			return err
		}

		for _, file := range files {
			if err := c.store.Delete(ctx, file.ObjectKey); err != nil {
				return err
			}

			if err := c.repo.DeleteLogFile(ctx, file.ID); err != nil {
				return err
			}
		}
	}
}

var (
	errorPattern = regexp.MustCompile(`(?i)\b(error|err|fatal|panic|critical|crit|emerg|alert)\b|level=(error|fatal)`)
	warnPattern  = regexp.MustCompile(`(?i)\b(warn|warning)\b|level=warn`)
	infoPattern  = regexp.MustCompile(`(?i)\b(info|notice|log)\b|level=info`)
	debugPattern = regexp.MustCompile(`(?i)\b(debug|trace)\b|level=debug`)

	// redisLevel reconoce el marcador de nivel de Redis: "1:M 03 Nov 2026 10:00:00.000 # ...".
	redisLevel = regexp.MustCompile(`^\d+:[A-Z] \d{2} \w{3} \d{4} [\d:.]+ ([.\-*#]) `)
)

// jsonLevel lee el nivel de una linea JSON con campo "level"; ok es false si la linea no es
// un objeto JSON o no lo trae.
func jsonLevel(message string) (string, bool) {
	trimmed := strings.TrimSpace(message)
	if !strings.HasPrefix(trimmed, "{") {
		return "", false
	}

	var entry struct {
		Level string `json:"level"`
	}

	if err := json.Unmarshal([]byte(trimmed), &entry); err != nil || entry.Level == "" {
		return "", false
	}

	name := strings.ToLower(entry.Level)
	if base, _, found := strings.Cut(name, "+"); found {
		name = base
	} else if base, _, found := strings.Cut(name, "-"); found {
		name = base
	}

	switch name {
	case "error", "fatal", "panic", "critical":
		return LevelError, true
	case "warn", "warning":
		return LevelWarn, true
	case "info", "notice":
		return LevelInfo, true
	case "debug", "trace":
		return LevelDebug, true
	}

	return LevelUnknown, true
}

// DetectLevel deduce el nivel de una linea a partir de su texto: los servicios Go (slog),
// PostgreSQL ("ERROR:", "LOG:"), Redis (". - * #") y RustFS escriben formatos distintos.
// Solo se mira el comienzo de la linea, donde todos ponen el nivel.
func DetectLevel(message string) string {
	// Los servicios de TurismoApp escriben JSON (slog.JSONHandler, COM-RNF-OBS-02): el
	// nivel es el campo "level" ("INFO", "WARN", "ERROR", "DEBUG" o con desplazamiento,
	// como "WARN+2").
	if level, ok := jsonLevel(message); ok {
		return level
	}

	if match := redisLevel.FindStringSubmatch(message); match != nil {
		switch match[1] {
		case "#":
			return LevelWarn
		case ".":
			return LevelDebug
		default:
			return LevelInfo
		}
	}

	head := message
	if len(head) > 120 {
		head = head[:120]
	}

	head = strings.ToValidUTF8(head, "")

	// Gana la palabra de nivel que aparece primero: en "INFO request error=nil" el nivel
	// es info aunque la linea mencione un error.
	level, first := LevelUnknown, len(head)+1

	for _, candidate := range []struct {
		level   string
		pattern *regexp.Regexp
	}{
		{LevelError, errorPattern},
		{LevelWarn, warnPattern},
		{LevelInfo, infoPattern},
		{LevelDebug, debugPattern},
	} {
		if index := candidate.pattern.FindStringIndex(head); index != nil && index[0] < first {
			level, first = candidate.level, index[0]
		}
	}

	return level
}
