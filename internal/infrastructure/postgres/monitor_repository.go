package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/AlexCream/go-monitoring-service/internal/monitor/application"
	"github.com/AlexCream/go-monitoring-service/internal/page"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MonitorRepository implementa monitor/application.Repository.
type MonitorRepository struct {
	pool *pgxpool.Pool
}

var _ application.Repository = (*MonitorRepository)(nil)

// NewMonitorRepository crea el repositorio.
func NewMonitorRepository(pool *pgxpool.Pool) *MonitorRepository {
	return &MonitorRepository{pool: pool}
}

// InsertSamples guarda las muestras; una repetida (mismo contenedor e instante) se ignora.
func (r *MonitorRepository) InsertSamples(ctx context.Context, samples []application.Sample) error {
	batch := &pgx.Batch{}

	for _, s := range samples {
		batch.Queue(`
			INSERT INTO container_samples (
				container, sampled_at, cpu_percent, memory_bytes, memory_limit_bytes, pids,
				net_rx_bps, net_tx_bps, block_read_bps, block_write_bps)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT DO NOTHING`,
			s.Container, s.SampledAt, s.CPUPercent, s.MemoryBytes, s.MemoryLimit, s.PIDs,
			s.NetRxBps, s.NetTxBps, s.BlockReadBps, s.BlockWriteBps)
	}

	return r.pool.SendBatch(ctx, batch).Close()
}

const sampleColumns = `container, sampled_at, cpu_percent, memory_bytes, memory_limit_bytes, pids,
	net_rx_bps, net_tx_bps, block_read_bps, block_write_bps`

func scanSample(row pgx.Row) (application.Sample, error) {
	var s application.Sample

	err := row.Scan(&s.Container, &s.SampledAt, &s.CPUPercent, &s.MemoryBytes, &s.MemoryLimit, &s.PIDs,
		&s.NetRxBps, &s.NetTxBps, &s.BlockReadBps, &s.BlockWriteBps)

	return s, err
}

// LatestSamples devuelve la ultima muestra de cada contenedor de la ultima hora.
func (r *MonitorRepository) LatestSamples(ctx context.Context) (map[string]application.Sample, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT DISTINCT ON (container) `+sampleColumns+`
		FROM container_samples
		WHERE sampled_at > now() - interval '1 hour'
		ORDER BY container, sampled_at DESC`)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	out := map[string]application.Sample{}

	for rows.Next() {
		sample, err := scanSample(rows)
		if err != nil {
			return nil, err
		}

		out[sample.Container] = sample
	}

	return out, rows.Err()
}

// HasSamples indica si hay muestras del contenedor.
func (r *MonitorRepository) HasSamples(ctx context.Context, container string) (bool, error) {
	var exists bool

	err := r.pool.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM container_samples WHERE container = $1)", container,
	).Scan(&exists)

	return exists, err
}

// Series agrega las muestras por tramos de step alineados al inicio del rango. Solo
// devuelve los tramos con muestras: un hueco indica que el contenedor no estaba en marcha
// o que el monitor no recolectaba.
func (r *MonitorRepository) Series(ctx context.Context, container string, from, to time.Time, step time.Duration) ([]application.SeriesPoint, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT date_bin($4::interval, sampled_at, $2) AS bucket,
		       AVG(cpu_percent), MAX(cpu_percent),
		       AVG(memory_bytes)::bigint, MAX(memory_bytes),
		       AVG(net_rx_bps), AVG(net_tx_bps), AVG(block_read_bps), AVG(block_write_bps),
		       COUNT(*)
		FROM container_samples
		WHERE container = $1 AND sampled_at >= $2 AND sampled_at < $3
		GROUP BY bucket
		ORDER BY bucket`, container, from, to, step)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	points := []application.SeriesPoint{}

	for rows.Next() {
		var p application.SeriesPoint

		if err := rows.Scan(&p.Time, &p.CPUPercentAvg, &p.CPUPercentMax, &p.MemoryBytesAvg, &p.MemoryBytesMax,
			&p.NetRxBps, &p.NetTxBps, &p.BlockReadBps, &p.BlockWriteBps, &p.Samples); err != nil {
			return nil, err
		}

		p.Time = p.Time.UTC()
		points = append(points, p)
	}

	return points, rows.Err()
}

// LogCursors devuelve hasta donde se leyeron los logs de cada contenedor.
func (r *MonitorRepository) LogCursors(ctx context.Context) (map[string]time.Time, error) {
	rows, err := r.pool.Query(ctx, "SELECT container, last_logged_at FROM log_cursors")
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	out := map[string]time.Time{}

	for rows.Next() {
		var (
			container string
			last      time.Time
		)

		if err := rows.Scan(&container, &last); err != nil {
			return nil, err
		}

		out[container] = last
	}

	return out, rows.Err()
}

// InsertLogs guarda las lineas y mueve el cursor en una transaccion: si falla, la
// siguiente pasada vuelve a leer las mismas lineas.
func (r *MonitorRepository) InsertLogs(ctx context.Context, container string, lines []application.LogLine, cursor time.Time) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	rows := make([][]any, 0, len(lines))

	for _, line := range lines {
		rows = append(rows, []any{container, line.LoggedAt, line.Stream, line.Level, line.Message})
	}

	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"log_lines"},
		[]string{"container", "logged_at", "stream", "level", "message"}, pgx.CopyFromRows(rows)); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO log_cursors (container, last_logged_at) VALUES ($1, $2)
		ON CONFLICT (container) DO UPDATE SET last_logged_at = EXCLUDED.last_logged_at, updated_at = now()`,
		container, cursor); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

const logColumns = "id, container, logged_at, stream, level, message"

func scanLogLines(rows pgx.Rows) ([]application.LogLine, error) {
	defer rows.Close()

	lines := []application.LogLine{}

	for rows.Next() {
		var line application.LogLine

		if err := rows.Scan(&line.ID, &line.Container, &line.LoggedAt, &line.Stream, &line.Level, &line.Message); err != nil {
			return nil, err
		}

		line.LoggedAt = line.LoggedAt.UTC()
		lines = append(lines, line)
	}

	return lines, rows.Err()
}

// QueryLogs devuelve las lineas que cumplen el filtro, la mas reciente primero.
func (r *MonitorRepository) QueryLogs(ctx context.Context, f application.LogFilter) ([]application.LogLine, error) {
	var q queryBuilder

	q.add("logged_at >= ? AND logged_at < ?", f.From, f.To)

	if len(f.Containers) > 0 {
		q.add("container = ANY(?)", f.Containers)
	}

	if len(f.Levels) > 0 {
		q.add("level = ANY(?)", f.Levels)
	}

	if f.Stream != "" {
		q.add("stream = ?", f.Stream)
	}

	if f.Query != "" {
		q.add(`message ILIKE ? ESCAPE '\'`, likePattern(f.Query))
	}

	if f.BeforeID > 0 {
		q.add("id < ?", f.BeforeID)
	}

	rows, err := r.pool.Query(ctx,
		"SELECT "+logColumns+" FROM log_lines"+q.where()+" ORDER BY logged_at DESC, id DESC LIMIT "+q.arg(f.Limit),
		q.args...)
	if err != nil {
		return nil, err
	}

	return scanLogLines(rows)
}

// PendingHours devuelve las horas con lineas, terminadas antes de before, que aun no
// tienen archivo. Las horas se cuentan en UTC.
func (r *MonitorRepository) PendingHours(ctx context.Context, before time.Time, limit int) ([]application.PendingHour, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT l.container, date_trunc('hour', l.logged_at, 'UTC') AS hour
		FROM log_lines l
		WHERE l.logged_at < date_trunc('hour', $1::timestamptz, 'UTC')
		  AND NOT EXISTS (
		      SELECT 1 FROM log_files f
		      WHERE f.container = l.container AND f.period_start = date_trunc('hour', l.logged_at, 'UTC'))
		GROUP BY 1, 2
		ORDER BY 2, 1
		LIMIT $2`, before, limit)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	var out []application.PendingHour

	for rows.Next() {
		var hour application.PendingHour

		if err := rows.Scan(&hour.Container, &hour.Start); err != nil {
			return nil, err
		}

		hour.Start = hour.Start.UTC()
		out = append(out, hour)
	}

	return out, rows.Err()
}

// HourLines devuelve las lineas de un contenedor en la hora que empieza en start.
func (r *MonitorRepository) HourLines(ctx context.Context, container string, start time.Time) ([]application.LogLine, error) {
	rows, err := r.pool.Query(ctx,
		"SELECT "+logColumns+" FROM log_lines WHERE container = $1 AND logged_at >= $2 AND logged_at < $3 ORDER BY logged_at, id",
		container, start, start.Add(time.Hour))
	if err != nil {
		return nil, err
	}

	return scanLogLines(rows)
}

// InsertLogFile registra un archivo archivado.
func (r *MonitorRepository) InsertLogFile(ctx context.Context, f application.LogFile) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO log_files (container, period_start, period_end, lines, size_bytes, object_key)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (container, period_start) DO NOTHING`,
		f.Container, f.PeriodStart, f.PeriodEnd, f.Lines, f.SizeBytes, f.ObjectKey)

	return err
}

const fileColumns = "id, container, period_start, period_end, lines, size_bytes, object_key, created_at"

func scanLogFile(row pgx.Row) (*application.LogFile, error) {
	var f application.LogFile

	if err := row.Scan(&f.ID, &f.Container, &f.PeriodStart, &f.PeriodEnd, &f.Lines, &f.SizeBytes, &f.ObjectKey, &f.CreatedAt); err != nil {
		return nil, err
	}

	f.PeriodStart, f.PeriodEnd, f.CreatedAt = f.PeriodStart.UTC(), f.PeriodEnd.UTC(), f.CreatedAt.UTC()

	return &f, nil
}

// ListLogFiles lista los archivos, los mas recientes primero.
func (r *MonitorRepository) ListLogFiles(ctx context.Context, f application.FileFilter, req page.Request) (page.Result[application.LogFile], error) {
	req = req.Normalize()

	var q queryBuilder

	if f.Container != "" {
		q.add("container = ?", f.Container)
	}

	// Un archivo entra si su hora se cruza con el rango.
	if !f.From.IsZero() {
		q.add("period_end > ?", f.From)
	}

	if !f.To.IsZero() {
		q.add("period_start < ?", f.To)
	}

	var total int

	if err := r.pool.QueryRow(ctx, "SELECT COUNT(*) FROM log_files"+q.where(), q.args...).Scan(&total); err != nil {
		return page.Result[application.LogFile]{}, err
	}

	rows, err := r.pool.Query(ctx,
		"SELECT "+fileColumns+" FROM log_files"+q.where()+
			" ORDER BY period_start DESC, container LIMIT "+q.arg(req.Limit)+" OFFSET "+q.arg(req.Offset),
		q.args...)
	if err != nil {
		return page.Result[application.LogFile]{}, err
	}

	defer rows.Close()

	var files []application.LogFile

	for rows.Next() {
		file, err := scanLogFile(rows)
		if err != nil {
			return page.Result[application.LogFile]{}, err
		}

		files = append(files, *file)
	}

	if err := rows.Err(); err != nil {
		return page.Result[application.LogFile]{}, err
	}

	return page.New(files, total, req), nil
}

// GetLogFile devuelve un archivo.
func (r *MonitorRepository) GetLogFile(ctx context.Context, id uuid.UUID) (*application.LogFile, error) {
	file, err := scanLogFile(r.pool.QueryRow(ctx, "SELECT "+fileColumns+" FROM log_files WHERE id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, application.ErrLogFileNotFound
	}

	return file, err
}

// ExpiredLogFiles devuelve archivos cuya hora termino antes de before.
func (r *MonitorRepository) ExpiredLogFiles(ctx context.Context, before time.Time, limit int) ([]application.LogFile, error) {
	rows, err := r.pool.Query(ctx,
		"SELECT "+fileColumns+" FROM log_files WHERE period_end < $1 ORDER BY period_start LIMIT $2", before, limit)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	var files []application.LogFile

	for rows.Next() {
		file, err := scanLogFile(rows)
		if err != nil {
			return nil, err
		}

		files = append(files, *file)
	}

	return files, rows.Err()
}

// DeleteLogFile borra el registro de un archivo.
func (r *MonitorRepository) DeleteLogFile(ctx context.Context, id uuid.UUID) error {
	_, err := r.pool.Exec(ctx, "DELETE FROM log_files WHERE id = $1", id)

	return err
}

// Purge borra las muestras y las lineas vencidas.
func (r *MonitorRepository) Purge(ctx context.Context, samplesBefore, linesBefore time.Time) (int64, int64, error) {
	samples, err := r.pool.Exec(ctx, "DELETE FROM container_samples WHERE sampled_at < $1", samplesBefore)
	if err != nil {
		return 0, 0, err
	}

	lines, err := r.pool.Exec(ctx, "DELETE FROM log_lines WHERE logged_at < $1", linesBefore)
	if err != nil {
		return samples.RowsAffected(), 0, err
	}

	return samples.RowsAffected(), lines.RowsAffected(), nil
}
