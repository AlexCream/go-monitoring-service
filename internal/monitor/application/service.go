package application

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/AlexCream/go-monitoring-service/internal/apperr"
	"github.com/AlexCream/go-monitoring-service/internal/docker"
	"github.com/AlexCream/go-monitoring-service/internal/page"
	"github.com/google/uuid"
)

var (
	ErrContainerNotFound = apperr.NotFound("container_not_found", "The container is not monitored")

	ErrLogFileNotFound = apperr.NotFound("log_file_not_found", "Log file not found")

	ErrInvalidFrom = apperr.Invalid("invalid_from", "from must be an RFC 3339 date-time")

	ErrInvalidTo = apperr.Invalid("invalid_to", "to must be an RFC 3339 date-time")

	ErrInvalidRange = apperr.Invalid("invalid_range", "from must be before to")

	ErrRangeTooLong = apperr.Invalid("range_too_long", "The range is longer than the data that is kept")

	ErrInvalidStep = apperr.Invalid("invalid_step", "step must be a duration between 10s and 24h (for example 5m)")

	ErrInvalidLevel = apperr.Invalid("invalid_level", "level must be a list of: error, warn, info, debug, unknown")

	ErrInvalidStream = apperr.Invalid("invalid_stream", "stream must be stdout or stderr")

	ErrInvalidContainer = apperr.Invalid("invalid_container", "container must be a compose service name")

	ErrInvalidQuery = apperr.Invalid("invalid_query", "q is too long (max 200 characters)")

	ErrDockerUnavailable = apperr.Unavailable("docker_unavailable", "The Docker API is not reachable")

	ErrProbeUnavailable = apperr.Unavailable("probe_unavailable", "The service could not be queried")
)

const (
	// maxSeriesPoints acota los puntos de una serie cuando el cliente no indica step.
	maxSeriesPoints = 300

	DefaultLogLimit = 100
	MaxLogLimit     = 500
	maxQueryLength  = 200
)

var containerName = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// DatabaseStats es el estado de PostgreSQL.
type DatabaseStats struct {
	Version          string             `json:"version"`
	StartedAt        time.Time          `json:"started_at"`
	MaxConnections   int                `json:"max_connections"`
	Connections      map[string]int     `json:"connections"`
	LongestQuerySecs float64            `json:"longest_query_seconds"`
	Databases        []DatabaseActivity `json:"databases"`
}

// DatabaseActivity es la actividad de una base de datos.
type DatabaseActivity struct {
	Name        string `json:"name"`
	SizeBytes   int64  `json:"size_bytes"`
	Connections int    `json:"connections"`
	Commits     int64  `json:"commits"`
	Rollbacks   int64  `json:"rollbacks"`
	// CacheHitRatio es la proporcion de bloques leidos de memoria (0 a 1).
	CacheHitRatio *float64 `json:"cache_hit_ratio"`
	Deadlocks     int64    `json:"deadlocks"`
	TempBytes     int64    `json:"temp_bytes"`
}

// CacheStats es el estado de Redis.
type CacheStats struct {
	Version          string  `json:"version"`
	UptimeSeconds    int64   `json:"uptime_seconds"`
	ConnectedClients int64   `json:"connected_clients"`
	UsedMemoryBytes  int64   `json:"used_memory_bytes"`
	PeakMemoryBytes  int64   `json:"peak_memory_bytes"`
	MaxMemoryBytes   int64   `json:"max_memory_bytes"`
	Fragmentation    float64 `json:"fragmentation_ratio"`
	OpsPerSecond     int64   `json:"ops_per_second"`
	TotalCommands    int64   `json:"total_commands"`
	KeyspaceHits     int64   `json:"keyspace_hits"`
	KeyspaceMisses   int64   `json:"keyspace_misses"`
	// HitRatio es aciertos / (aciertos + fallos); null sin lecturas.
	HitRatio    *float64 `json:"hit_ratio"`
	EvictedKeys int64    `json:"evicted_keys"`
	ExpiredKeys int64    `json:"expired_keys"`
	Keys        int64    `json:"keys"`
}

// Probe consulta el estado de un servicio de apoyo.
type Probe[T any] interface {
	Stats(ctx context.Context) (*T, error)
}

// HostInfo describe la maquina anfitriona.
type HostInfo struct {
	CPUs            int    `json:"cpus"`
	MemoryBytes     int64  `json:"memory_bytes"`
	DockerVersion   string `json:"docker_version"`
	OperatingSystem string `json:"operating_system"`
	KernelVersion   string `json:"kernel_version"`
}

// ContainerStatus es el estado actual de un contenedor y su ultima muestra.
type ContainerStatus struct {
	Name         string     `json:"name"`
	ContainerID  string     `json:"container_id"`
	Image        string     `json:"image"`
	State        string     `json:"state"`
	Health       *string    `json:"health"`
	StartedAt    *time.Time `json:"started_at"`
	RestartCount int        `json:"restart_count"`
	Usage        *Usage     `json:"usage"`
}

// Usage es la ultima muestra de un contenedor, con el porcentaje de memoria.
type Usage struct {
	Sample

	MemoryPercent *float64 `json:"memory_percent"`
}

// Overview es el estado general del sistema.
type Overview struct {
	CollectedAt time.Time         `json:"collected_at"`
	Host        HostInfo          `json:"host"`
	Containers  []ContainerStatus `json:"containers"`
	// UsageUnavailable indica que no se pudo leer el ultimo consumo (la base del monitor
	// no responde): el estado de los contenedores sale de Docker y llega igual, sin
	// "usage" (DEF-071-05-17).
	UsageUnavailable bool `json:"usage_unavailable,omitempty"`
}

// Series es el consumo de un contenedor en el tiempo.
type Series struct {
	Container string        `json:"container"`
	From      time.Time     `json:"from"`
	To        time.Time     `json:"to"`
	Step      string        `json:"step"`
	Points    []SeriesPoint `json:"points"`
}

// LogPage es una pagina de logs, de la mas reciente a la mas antigua.
type LogPage struct {
	Items []LogLine `json:"items"`
	// NextBeforeID es el valor de before_id para la pagina siguiente; null si no hay mas.
	NextBeforeID *int64 `json:"next_before_id"`
}

// ServiceConfig son los limites de las consultas (coinciden con la retencion).
type ServiceConfig struct {
	MetricsRetention time.Duration
	LogDBRetention   time.Duration
	SampleInterval   time.Duration
}

// Service implementa las consultas del panel.
type Service struct {
	docker   Docker
	repo     Repository
	store    ObjectStore
	database Probe[DatabaseStats]
	cache    Probe[CacheStats]
	config   ServiceConfig
	now      func() time.Time
}

// NewService crea el servicio de consultas.
func NewService(dockerAPI Docker, repo Repository, store ObjectStore, database Probe[DatabaseStats], cache Probe[CacheStats], config ServiceConfig) *Service {
	defaults := CollectorConfig{}.withDefaults()

	if config.MetricsRetention <= 0 {
		config.MetricsRetention = defaults.MetricsRetention
	}

	if config.LogDBRetention <= 0 {
		config.LogDBRetention = defaults.LogDBRetention
	}

	if config.SampleInterval <= 0 {
		config.SampleInterval = defaults.SampleInterval
	}

	return &Service{
		docker: dockerAPI, repo: repo, store: store, database: database, cache: cache,
		config: config, now: time.Now,
	}
}

// Overview devuelve la maquina, los contenedores del proyecto y su ultima muestra.
func (s *Service) Overview(ctx context.Context) (*Overview, error) {
	info, err := s.docker.Info(ctx)
	if err != nil {
		slog.WarnContext(ctx, "docker info", "error", err)

		return nil, ErrDockerUnavailable
	}

	containers, err := s.docker.Containers(ctx)
	if err != nil {
		slog.WarnContext(ctx, "docker containers", "error", err)

		return nil, ErrDockerUnavailable
	}

	// Sin base solo se pierde el consumo: el estado de cada contenedor viene de Docker y
	// el panel debe seguir mostrandolo (PF-MET-12, DEF-071-05-17).
	latest, err := s.repo.LatestSamples(ctx)
	usageUnavailable := err != nil

	if err != nil {
		slog.WarnContext(ctx, "ultimo consumo no disponible", "error", err)
	}

	out := Overview{
		CollectedAt: s.now().UTC(),
		Host: HostInfo{
			CPUs:            info.CPUs,
			MemoryBytes:     info.MemoryBytes,
			DockerVersion:   info.ServerVersion,
			OperatingSystem: info.OperatingSystem,
			KernelVersion:   info.KernelVersion,
		},
		Containers:       []ContainerStatus{},
		UsageUnavailable: usageUnavailable,
	}

	for _, container := range containers {
		status := ContainerStatus{
			Name:        container.Service,
			ContainerID: shortID(container.ID),
			Image:       container.Image,
			State:       container.State,
		}

		if details, err := s.docker.Inspect(ctx, container.ID); err == nil {
			status.StartedAt = details.StartedAt
			status.RestartCount = details.RestartCount

			if details.Health != "" {
				status.Health = &details.Health
			}
		} else if !errors.Is(err, docker.ErrNotFound) {
			slog.WarnContext(ctx, "docker inspect", "container", container.Service, "error", err)
		}

		// La ultima muestra solo describe el consumo actual si el contenedor sigue en marcha.
		if sample, ok := latest[container.Service]; ok && container.State == "running" {
			usage := &Usage{Sample: sample}

			if sample.MemoryLimit > 0 {
				percent := float64(sample.MemoryBytes) / float64(sample.MemoryLimit) * 100
				usage.MemoryPercent = &percent
			}

			status.Usage = usage
		}

		out.Containers = append(out.Containers, status)
	}

	sort.Slice(out.Containers, func(i, j int) bool { return out.Containers[i].Name < out.Containers[j].Name })

	return &out, nil
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}

	return id
}

// TimeRange interpreta from y to (RFC 3339). Sin to, termina ahora; sin from, abarca
// defaultWindow antes de to. El rango no puede superar maxWindow.
func (s *Service) TimeRange(from, to string, defaultWindow, maxWindow time.Duration) (time.Time, time.Time, error) {
	end := s.now().UTC()

	if to != "" {
		parsed, err := time.Parse(time.RFC3339, to)
		if err != nil {
			return time.Time{}, time.Time{}, ErrInvalidTo
		}

		end = parsed.UTC()
	}

	start := end.Add(-defaultWindow)

	if from != "" {
		parsed, err := time.Parse(time.RFC3339, from)
		if err != nil {
			return time.Time{}, time.Time{}, ErrInvalidFrom
		}

		start = parsed.UTC()
	}

	if !start.Before(end) {
		return time.Time{}, time.Time{}, ErrInvalidRange
	}

	if end.Sub(start) > maxWindow {
		return time.Time{}, time.Time{}, ErrRangeTooLong
	}

	return start, end, nil
}

// OptionalRange interpreta from y to cuando ambos son opcionales (la lista de archivos):
// el que falta queda en cero y no limita.
func OptionalRange(from, to string) (time.Time, time.Time, error) {
	var start, end time.Time

	if from != "" {
		parsed, err := time.Parse(time.RFC3339, from)
		if err != nil {
			return start, end, ErrInvalidFrom
		}

		start = parsed.UTC()
	}

	if to != "" {
		parsed, err := time.Parse(time.RFC3339, to)
		if err != nil {
			return start, end, ErrInvalidTo
		}

		end = parsed.UTC()
	}

	return start, end, nil
}

// MetricsRange es el rango de una serie de consumo: por defecto la ultima hora y como
// maximo la retencion de las muestras.
func (s *Service) MetricsRange(from, to string) (time.Time, time.Time, error) {
	return s.TimeRange(from, to, time.Hour, s.config.MetricsRetention)
}

// LogsRange es el rango de una consulta de logs: por defecto las ultimas 24 horas y como
// maximo lo que se conserva en la base.
func (s *Service) LogsRange(from, to string) (time.Time, time.Time, error) {
	return s.TimeRange(from, to, 24*time.Hour, s.config.LogDBRetention)
}

// niceSteps son los tramos que se eligen cuando el cliente no indica step.
var niceSteps = []time.Duration{
	30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute,
	15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour,
}

// ContainerSeries devuelve el consumo de un contenedor agregado por tramos. step vacio
// elige un tramo que deja como mucho maxSeriesPoints puntos.
func (s *Service) ContainerSeries(ctx context.Context, container string, from, to time.Time, step string) (*Series, error) {
	if !containerName.MatchString(container) {
		return nil, ErrInvalidContainer
	}

	var width time.Duration

	if step != "" {
		parsed, err := time.ParseDuration(step)
		if err != nil || parsed < 10*time.Second || parsed > 24*time.Hour {
			return nil, ErrInvalidStep
		}

		width = parsed
	} else {
		width = niceSteps[len(niceSteps)-1]

		for _, candidate := range niceSteps {
			if candidate >= s.config.SampleInterval && to.Sub(from)/candidate <= maxSeriesPoints {
				width = candidate

				break
			}
		}
	}

	if to.Sub(from)/width > 5000 {
		return nil, ErrInvalidStep
	}

	if err := s.ensureContainer(ctx, container); err != nil {
		return nil, err
	}

	points, err := s.repo.Series(ctx, container, from, to, width)
	if err != nil {
		return nil, err
	}

	if points == nil {
		points = []SeriesPoint{}
	}

	return &Series{Container: container, From: from, To: to, Step: width.String(), Points: points}, nil
}

// ensureContainer comprueba que el contenedor es del proyecto o tiene historial.
func (s *Service) ensureContainer(ctx context.Context, container string) error {
	known, err := s.repo.HasSamples(ctx, container)
	if err != nil || known {
		return err
	}

	containers, err := s.docker.Containers(ctx)
	if err != nil {
		return ErrDockerUnavailable
	}

	for _, item := range containers {
		if item.Service == container {
			return nil
		}
	}

	return ErrContainerNotFound
}

// Database devuelve el estado de PostgreSQL.
func (s *Service) Database(ctx context.Context) (*DatabaseStats, error) {
	stats, err := s.database.Stats(ctx)
	if err != nil {
		slog.WarnContext(ctx, "database probe", "error", err)

		return nil, ErrProbeUnavailable
	}

	return stats, nil
}

// Cache devuelve el estado de Redis.
func (s *Service) Cache(ctx context.Context) (*CacheStats, error) {
	stats, err := s.cache.Stats(ctx)
	if err != nil {
		slog.WarnContext(ctx, "cache probe", "error", err)

		return nil, ErrProbeUnavailable
	}

	return stats, nil
}

// LogQuery son los parametros de la consulta de logs tal como llegan.
type LogQuery struct {
	Containers string
	Levels     string
	Stream     string
	Query      string
	From       time.Time
	To         time.Time
	BeforeID   int64
	Limit      int
}

func splitList(value string) []string {
	var out []string

	for _, part := range strings.Split(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}

	return out
}

// Logs devuelve las lineas que cumplen el filtro, de la mas reciente a la mas antigua.
func (s *Service) Logs(ctx context.Context, in LogQuery) (*LogPage, error) {
	filter := LogFilter{From: in.From, To: in.To, BeforeID: in.BeforeID, Limit: in.Limit}

	for _, container := range splitList(in.Containers) {
		if !containerName.MatchString(container) {
			return nil, ErrInvalidContainer
		}

		filter.Containers = append(filter.Containers, container)
	}

	for _, level := range splitList(strings.ToLower(in.Levels)) {
		switch level {
		case LevelError, LevelWarn, LevelInfo, LevelDebug, LevelUnknown:
			filter.Levels = append(filter.Levels, level)
		default:
			return nil, ErrInvalidLevel
		}
	}

	switch in.Stream {
	case "", "stdout", "stderr":
		filter.Stream = in.Stream
	default:
		return nil, ErrInvalidStream
	}

	filter.Query = strings.TrimSpace(in.Query)
	if len([]rune(filter.Query)) > maxQueryLength {
		return nil, ErrInvalidQuery
	}

	if err := s.ensureLogContainers(ctx, filter.Containers); err != nil {
		return nil, err
	}

	if filter.Limit <= 0 {
		filter.Limit = DefaultLogLimit
	}

	if filter.Limit > MaxLogLimit {
		filter.Limit = MaxLogLimit
	}

	// Se pide una linea de mas para saber si hay otra pagina.
	query := filter
	query.Limit++

	lines, err := s.repo.QueryLogs(ctx, query)
	if err != nil {
		return nil, err
	}

	out := LogPage{Items: lines}

	if len(lines) > filter.Limit {
		out.Items = lines[:filter.Limit]
		next := out.Items[len(out.Items)-1].ID
		out.NextBeforeID = &next
	}

	if out.Items == nil {
		out.Items = []LogLine{}
	}

	return &out, nil
}

// ensureLogContainers rechaza (400 invalid_container, CU-49) los servicios que no son del
// proyecto ni tienen historial. Si Docker no responde no se bloquea la consulta: los logs
// salen de la base y siguen disponibles.
func (s *Service) ensureLogContainers(ctx context.Context, containers []string) error {
	var listed []docker.Container

	fetched := false

	for _, container := range containers {
		known, err := s.repo.HasSamples(ctx, container)
		if err != nil {
			return err
		}

		if known {
			continue
		}

		if !fetched {
			fetched = true

			items, err := s.docker.Containers(ctx)
			if err != nil {
				return nil
			}

			listed = items
		}

		found := false

		for _, item := range listed {
			if item.Service == container {
				found = true

				break
			}
		}

		if !found {
			return ErrInvalidContainer
		}
	}

	return nil
}

// LogFiles lista los archivos de log, los mas recientes primero.
func (s *Service) LogFiles(ctx context.Context, filter FileFilter, req page.Request) (page.Result[LogFile], error) {
	if filter.Container != "" && !containerName.MatchString(filter.Container) {
		return page.Result[LogFile]{}, ErrInvalidContainer
	}

	if !filter.From.IsZero() && !filter.To.IsZero() && !filter.From.Before(filter.To) {
		return page.Result[LogFile]{}, ErrInvalidRange
	}

	return s.repo.ListLogFiles(ctx, filter, req)
}

// OpenLogFile abre un archivo de log para descargarlo.
func (s *Service) OpenLogFile(ctx context.Context, id uuid.UUID) (*LogFile, io.ReadCloser, error) {
	file, err := s.repo.GetLogFile(ctx, id)
	if err != nil {
		return nil, nil, err
	}

	body, err := s.store.Open(ctx, file.ObjectKey)
	if err != nil {
		return nil, nil, err
	}

	return file, body, nil
}
