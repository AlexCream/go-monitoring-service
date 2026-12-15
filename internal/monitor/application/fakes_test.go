package application

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/AlexCream/go-monitoring-service/internal/docker"
	"github.com/AlexCream/go-monitoring-service/internal/page"
	"github.com/google/uuid"
)

var errFake = errors.New("fallo simulado")

// failSet indica que metodos del doble deben fallar.
type failSet map[string]error

func (f failSet) err(method string) error { return f[method] }

// fakeDocker simula la API de Docker.
type fakeDocker struct {
	mu         sync.Mutex
	fail       failSet
	info       docker.Info
	containers []docker.Container
	details    map[string]*docker.Details
	detailErr  map[string]error
	usage      map[string]*docker.Usage
	usageErr   map[string]error
	logs       map[string][]docker.LogEntry
	logsErr    map[string]error
	logsSince  map[string]time.Time
}

func newFakeDocker() *fakeDocker {
	return &fakeDocker{
		fail:      failSet{},
		details:   map[string]*docker.Details{},
		detailErr: map[string]error{},
		usage:     map[string]*docker.Usage{},
		usageErr:  map[string]error{},
		logs:      map[string][]docker.LogEntry{},
		logsErr:   map[string]error{},
		logsSince: map[string]time.Time{},
	}
}

func (d *fakeDocker) Ping(context.Context) error { return d.fail.err("Ping") }

func (d *fakeDocker) Info(context.Context) (*docker.Info, error) {
	if err := d.fail.err("Info"); err != nil {
		return nil, err
	}

	info := d.info

	return &info, nil
}

func (d *fakeDocker) Containers(context.Context) ([]docker.Container, error) {
	if err := d.fail.err("Containers"); err != nil {
		return nil, err
	}

	return d.containers, nil
}

func (d *fakeDocker) Inspect(_ context.Context, id string) (*docker.Details, error) {
	if err := d.detailErr[id]; err != nil {
		return nil, err
	}

	if details, ok := d.details[id]; ok {
		return details, nil
	}

	return &docker.Details{}, nil
}

func (d *fakeDocker) Stats(_ context.Context, id string) (*docker.Usage, error) {
	if err := d.usageErr[id]; err != nil {
		return nil, err
	}

	return d.usage[id], nil
}

func (d *fakeDocker) Logs(_ context.Context, id string, since time.Time, _ int, _ bool) ([]docker.LogEntry, error) {
	d.mu.Lock()
	d.logsSince[id] = since
	d.mu.Unlock()

	if err := d.logsErr[id]; err != nil {
		return nil, err
	}

	return d.logs[id], nil
}

// fakeRepo es el almacenamiento en memoria del monitor.
type fakeRepo struct {
	mu   sync.Mutex
	fail failSet

	latest     map[string]Sample
	hasSamples map[string]bool
	points     []SeriesPoint
	seriesStep time.Duration

	inserted [][]Sample

	cursors     map[string]time.Time
	loggedLines map[string][]LogLine
	logCursor   map[string]time.Time

	queryResult []LogLine
	lastFilter  LogFilter

	pending   []PendingHour
	hourLines map[string][]LogLine
	files     []LogFile

	fileList page.Result[LogFile]
	logFile  *LogFile

	expired    [][]LogFile // una tanda por llamada
	deleted    []uuid.UUID
	purgedWith [2]time.Time
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		fail:        failSet{},
		latest:      map[string]Sample{},
		hasSamples:  map[string]bool{},
		cursors:     map[string]time.Time{},
		loggedLines: map[string][]LogLine{},
		logCursor:   map[string]time.Time{},
		hourLines:   map[string][]LogLine{},
	}
}

func (r *fakeRepo) InsertSamples(_ context.Context, samples []Sample) error {
	if err := r.fail.err("InsertSamples"); err != nil {
		return err
	}

	r.mu.Lock()
	r.inserted = append(r.inserted, samples)
	r.mu.Unlock()

	return nil
}

func (r *fakeRepo) LatestSamples(context.Context) (map[string]Sample, error) {
	return r.latest, r.fail.err("LatestSamples")
}

func (r *fakeRepo) Series(_ context.Context, _ string, _, _ time.Time, step time.Duration) ([]SeriesPoint, error) {
	r.seriesStep = step

	return r.points, r.fail.err("Series")
}

func (r *fakeRepo) HasSamples(_ context.Context, container string) (bool, error) {
	return r.hasSamples[container], r.fail.err("HasSamples")
}

func (r *fakeRepo) LogCursors(context.Context) (map[string]time.Time, error) {
	return r.cursors, r.fail.err("LogCursors")
}

func (r *fakeRepo) InsertLogs(_ context.Context, container string, lines []LogLine, cursor time.Time) error {
	if err := r.fail.err("InsertLogs"); err != nil {
		return err
	}

	r.mu.Lock()
	r.loggedLines[container] = append(r.loggedLines[container], lines...)
	r.logCursor[container] = cursor
	r.mu.Unlock()

	return nil
}

func (r *fakeRepo) QueryLogs(_ context.Context, filter LogFilter) ([]LogLine, error) {
	r.lastFilter = filter

	return r.queryResult, r.fail.err("QueryLogs")
}

func (r *fakeRepo) PendingHours(context.Context, time.Time, int) ([]PendingHour, error) {
	return r.pending, r.fail.err("PendingHours")
}

func (r *fakeRepo) HourLines(_ context.Context, container string, _ time.Time) ([]LogLine, error) {
	return r.hourLines[container], r.fail.err("HourLines")
}

func (r *fakeRepo) InsertLogFile(_ context.Context, file LogFile) error {
	if err := r.fail.err("InsertLogFile"); err != nil {
		return err
	}

	r.files = append(r.files, file)

	return nil
}

func (r *fakeRepo) ListLogFiles(context.Context, FileFilter, page.Request) (page.Result[LogFile], error) {
	return r.fileList, r.fail.err("ListLogFiles")
}

func (r *fakeRepo) GetLogFile(context.Context, uuid.UUID) (*LogFile, error) {
	if err := r.fail.err("GetLogFile"); err != nil {
		return nil, err
	}

	return r.logFile, nil
}

func (r *fakeRepo) ExpiredLogFiles(context.Context, time.Time, int) ([]LogFile, error) {
	if err := r.fail.err("ExpiredLogFiles"); err != nil {
		return nil, err
	}

	if len(r.expired) == 0 {
		return nil, nil
	}

	batch := r.expired[0]
	r.expired = r.expired[1:]

	return batch, nil
}

func (r *fakeRepo) DeleteLogFile(_ context.Context, id uuid.UUID) error {
	if err := r.fail.err("DeleteLogFile"); err != nil {
		return err
	}

	r.deleted = append(r.deleted, id)

	return nil
}

func (r *fakeRepo) Purge(_ context.Context, samplesBefore, linesBefore time.Time) (int64, int64, error) {
	r.purgedWith = [2]time.Time{samplesBefore, linesBefore}

	return 0, 0, r.fail.err("Purge")
}

// fakeStore es el almacenamiento de objetos en memoria.
type fakeStore struct {
	fail    failSet
	objects map[string][]byte
	types   map[string]string
	deleted []string
}

func newFakeStore() *fakeStore {
	return &fakeStore{fail: failSet{}, objects: map[string][]byte{}, types: map[string]string{}}
}

func (s *fakeStore) Put(_ context.Context, key, contentType string, body io.Reader, _ int64) error {
	if err := s.fail.err("Put"); err != nil {
		return err
	}

	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}

	s.objects[key], s.types[key] = data, contentType

	return nil
}

func (s *fakeStore) Open(_ context.Context, key string) (io.ReadCloser, error) {
	if err := s.fail.err("Open"); err != nil {
		return nil, err
	}

	return io.NopCloser(bytes.NewReader(s.objects[key])), nil
}

func (s *fakeStore) Delete(_ context.Context, keys ...string) error {
	if err := s.fail.err("Delete"); err != nil {
		return err
	}

	s.deleted = append(s.deleted, keys...)

	return nil
}

// fakeProbe devuelve estadisticas fijas o un error.
type fakeProbe[T any] struct {
	stats *T
	err   error
}

func (p fakeProbe[T]) Stats(context.Context) (*T, error) { return p.stats, p.err }
