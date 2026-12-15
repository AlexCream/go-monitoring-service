// Package application (monitor) recolecta el consumo de recursos y los registros de los
// contenedores de TurismoApp, los guarda y los ofrece al panel de administracion.
//
// La recoleccion corre en segundo plano (Collector): muestras de consumo, copia de los
// logs a la base de datos, archivado por hora en el almacenamiento de objetos y limpieza
// segun la retencion. Las consultas (Service) solo leen.
package application

import (
	"context"
	"io"
	"time"

	"github.com/AlexCream/go-monitoring-service/internal/docker"
	"github.com/AlexCream/go-monitoring-service/internal/page"
	"github.com/google/uuid"
)

// Niveles de log. Se deducen del texto de la linea (ver DetectLevel).
const (
	LevelError   = "error"
	LevelWarn    = "warn"
	LevelInfo    = "info"
	LevelDebug   = "debug"
	LevelUnknown = "unknown"
)

// Docker es la API de Docker que usa el monitor (la implementa docker.Client).
type Docker interface {
	Ping(ctx context.Context) error
	Info(ctx context.Context) (*docker.Info, error)
	Containers(ctx context.Context) ([]docker.Container, error)
	Inspect(ctx context.Context, id string) (*docker.Details, error)
	Stats(ctx context.Context, id string) (*docker.Usage, error)
	Logs(ctx context.Context, id string, since time.Time, max int, tty bool) ([]docker.LogEntry, error)
}

// ObjectStore guarda los archivos de log (bucket privado).
type ObjectStore interface {
	Put(ctx context.Context, key, contentType string, body io.Reader, size int64) error
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, keys ...string) error
}

// Sample es una muestra de consumo de un contenedor.
type Sample struct {
	Container   string    `json:"-"`
	SampledAt   time.Time `json:"sampled_at"`
	CPUPercent  float64   `json:"cpu_percent"`
	MemoryBytes int64     `json:"memory_bytes"`
	MemoryLimit int64     `json:"memory_limit_bytes"`
	PIDs        int       `json:"pids"`
	// Tasas en bytes por segundo respecto a la muestra anterior; null en la primera.
	NetRxBps      *float64 `json:"net_rx_bps"`
	NetTxBps      *float64 `json:"net_tx_bps"`
	BlockReadBps  *float64 `json:"block_read_bps"`
	BlockWriteBps *float64 `json:"block_write_bps"`
}

// LogLine es una linea de log guardada.
type LogLine struct {
	ID        int64     `json:"id"`
	Container string    `json:"container"`
	LoggedAt  time.Time `json:"logged_at"`
	Stream    string    `json:"stream"`
	Level     string    `json:"level"`
	Message   string    `json:"message"`
}

// LogFile es un archivo de log archivado: las lineas de un contenedor en una hora.
type LogFile struct {
	ID          uuid.UUID `json:"id"`
	Container   string    `json:"container"`
	PeriodStart time.Time `json:"period_start"`
	PeriodEnd   time.Time `json:"period_end"`
	Lines       int       `json:"lines"`
	SizeBytes   int64     `json:"size_bytes"`
	ObjectKey   string    `json:"-"`
	CreatedAt   time.Time `json:"created_at"`
}

// FileName es el nombre con que se descarga el archivo.
func (f LogFile) FileName() string {
	return f.Container + "-" + f.PeriodStart.UTC().Format("20060102T15") + "Z.jsonl.gz"
}

// PendingHour es una hora de logs de un contenedor que aun no se archiva.
type PendingHour struct {
	Container string
	Start     time.Time
}

// LogFilter filtra la consulta de logs.
type LogFilter struct {
	Containers []string
	Levels     []string
	Stream     string
	// Query busca el texto literal (sin distinguir mayusculas).
	Query string
	From  time.Time
	To    time.Time
	// BeforeID pagina hacia atras: solo lineas con id menor.
	BeforeID int64
	Limit    int
}

// FileFilter filtra la lista de archivos.
type FileFilter struct {
	Container string
	From      time.Time
	To        time.Time
}

// SeriesPoint es el consumo agregado de un tramo de la serie.
type SeriesPoint struct {
	Time           time.Time `json:"time"`
	CPUPercentAvg  float64   `json:"cpu_percent_avg"`
	CPUPercentMax  float64   `json:"cpu_percent_max"`
	MemoryBytesAvg int64     `json:"memory_bytes_avg"`
	MemoryBytesMax int64     `json:"memory_bytes_max"`
	NetRxBps       *float64  `json:"net_rx_bps"`
	NetTxBps       *float64  `json:"net_tx_bps"`
	BlockReadBps   *float64  `json:"block_read_bps"`
	BlockWriteBps  *float64  `json:"block_write_bps"`
	Samples        int       `json:"samples"`
}

// Repository es el almacenamiento del monitor.
type Repository interface {
	InsertSamples(ctx context.Context, samples []Sample) error
	LatestSamples(ctx context.Context) (map[string]Sample, error)
	Series(ctx context.Context, container string, from, to time.Time, step time.Duration) ([]SeriesPoint, error)
	HasSamples(ctx context.Context, container string) (bool, error)

	LogCursors(ctx context.Context) (map[string]time.Time, error)
	// InsertLogs guarda las lineas y mueve el cursor del contenedor en la misma transaccion.
	InsertLogs(ctx context.Context, container string, lines []LogLine, cursor time.Time) error
	QueryLogs(ctx context.Context, filter LogFilter) ([]LogLine, error)

	PendingHours(ctx context.Context, before time.Time, limit int) ([]PendingHour, error)
	HourLines(ctx context.Context, container string, start time.Time) ([]LogLine, error)
	InsertLogFile(ctx context.Context, file LogFile) error
	ListLogFiles(ctx context.Context, filter FileFilter, req page.Request) (page.Result[LogFile], error)
	GetLogFile(ctx context.Context, id uuid.UUID) (*LogFile, error)
	ExpiredLogFiles(ctx context.Context, before time.Time, limit int) ([]LogFile, error)
	DeleteLogFile(ctx context.Context, id uuid.UUID) error

	// Purge borra las muestras y las lineas anteriores a sus limites.
	Purge(ctx context.Context, samplesBefore, linesBefore time.Time) (samples int64, lines int64, err error)
}
