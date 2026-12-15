package app_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlexCream/go-monitoring-service/internal/app"
	"github.com/AlexCream/go-monitoring-service/internal/auth"
	"github.com/AlexCream/go-monitoring-service/internal/docker"
	"github.com/AlexCream/go-monitoring-service/internal/infrastructure/postgres"
	"github.com/AlexCream/go-monitoring-service/internal/monitor/application"
	"github.com/AlexCream/go-monitoring-service/internal/testsupport"
	"github.com/google/uuid"
)

// fakeDocker simula la API de Docker con dos contenedores: content en marcha y redis
// detenido.
type fakeDocker struct {
	mu    sync.Mutex
	stats []*docker.Usage
	logs  []docker.LogEntry
}

func (f *fakeDocker) Ping(context.Context) error { return nil }

func (f *fakeDocker) Info(context.Context) (*docker.Info, error) {
	return &docker.Info{CPUs: 4, MemoryBytes: 8 << 30, ServerVersion: "27.3.1", OperatingSystem: "Ubuntu 24.04"}, nil
}

func (f *fakeDocker) Containers(context.Context) ([]docker.Container, error) {
	return []docker.Container{
		{ID: "aaaaaaaaaaaaaaaa", Service: "content", Name: "turismoapp-content", Image: "turismoapp-content:release", State: "running"},
		{ID: "bbbbbbbbbbbbbbbb", Service: "redis", Name: "turismoapp-redis", Image: "redis:7-alpine", State: "exited"},
	}, nil
}

func (f *fakeDocker) Inspect(_ context.Context, id string) (*docker.Details, error) {
	started := time.Now().Add(-time.Hour).UTC()

	if id == "aaaaaaaaaaaaaaaa" {
		return &docker.Details{Running: true, Status: "running", Health: "healthy", StartedAt: &started, RestartCount: 1}, nil
	}

	return &docker.Details{Status: "exited"}, nil
}

func (f *fakeDocker) Stats(context.Context, string) (*docker.Usage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	usage := f.stats[0]
	if len(f.stats) > 1 {
		f.stats = f.stats[1:]
	}

	return usage, nil
}

// Logs devuelve las lineas posteriores a since, como Docker.
func (f *fakeDocker) Logs(_ context.Context, id string, since time.Time, max int, _ bool) ([]docker.LogEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []docker.LogEntry

	for _, entry := range f.logs {
		if id == "aaaaaaaaaaaaaaaa" && !entry.Time.Before(since) && (max <= 0 || len(out) < max) {
			out = append(out, entry)
		}
	}

	return out, nil
}

type memoryStore struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (s *memoryStore) Put(_ context.Context, key, _ string, body io.Reader, _ int64) error {
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.objects[key] = data

	return nil
}

func (s *memoryStore) Open(_ context.Context, key string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, ok := s.objects[key]
	if !ok {
		return nil, fmt.Errorf("object %s not found", key)
	}

	return io.NopCloser(bytes.NewReader(data)), nil
}

func (s *memoryStore) Delete(_ context.Context, keys ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, key := range keys {
		delete(s.objects, key)
	}

	return nil
}

type fakeCache struct{}

func (fakeCache) Stats(context.Context) (*application.CacheStats, error) {
	ratio := 0.75

	return &application.CacheStats{Version: "7.4.1", UsedMemoryBytes: 1 << 20, KeyspaceHits: 3, KeyspaceMisses: 1, HitRatio: &ratio}, nil
}

type env struct {
	t         *testing.T
	server    *httptest.Server
	collector *application.Collector
	store     *memoryStore
	admin     string
	support   string
	docker    *fakeDocker
	repo      *postgres.MonitorRepository
}

func newEnv(t *testing.T) *env {
	t.Helper()

	pool := testsupport.Pool(t)
	issuer := testsupport.NewTokenIssuer(t)

	now := time.Now().UTC()
	twoHoursAgo := now.Add(-2 * time.Hour).Truncate(time.Hour).Add(10 * time.Minute)

	fake := &fakeDocker{
		stats: []*docker.Usage{
			{Read: now.Add(-30 * time.Second), CPUPercent: 10, MemoryBytes: 100 << 20, MemoryLimit: 1 << 30, PIDs: 8, NetRx: 1000, NetTx: 500},
			{Read: now, CPUPercent: 30, MemoryBytes: 200 << 20, MemoryLimit: 1 << 30, PIDs: 9, NetRx: 4000, NetTx: 500},
		},
		logs: []docker.LogEntry{
			{Time: twoHoursAgo, Stream: "stdout", Message: "2026/11/03 08:10:00 INFO TurismoApp content API connected to PostgreSQL"},
			{Time: twoHoursAgo.Add(time.Second), Stream: "stderr", Message: "2026/11/03 08:10:01 ERROR internal error path=/api/v1/places"},
			{Time: now.Add(-time.Minute), Stream: "stdout", Message: "2026/11/03 10:00:00 WARN jwks refresh failed"},
		},
	}

	repo := postgres.NewMonitorRepository(pool)
	store := &memoryStore{objects: map[string][]byte{}}

	config := application.CollectorConfig{InitialLogWindow: 3 * time.Hour}

	service := application.NewService(fake, repo, store, postgres.NewDatabaseProbe(pool), fakeCache{}, application.ServiceConfig{})

	server := httptest.NewServer(app.NewHandler(app.Deps{Pool: pool, Service: service, Verifier: issuer.Verifier()}))
	t.Cleanup(server.Close)

	return &env{
		t:         t,
		server:    server,
		collector: application.NewCollector(fake, repo, store, config),
		store:     store,
		admin:     issuer.Token(uuid.New(), true, auth.RoleAdministrator),
		support:   issuer.Token(uuid.New(), true, auth.RoleSupport),
		docker:    fake,
		repo:      repo,
	}
}

func (e *env) get(path, token string) (int, http.Header, []byte) {
	e.t.Helper()

	req, _ := http.NewRequest(http.MethodGet, e.server.URL+path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}

	defer res.Body.Close()

	body, _ := io.ReadAll(res.Body)

	return res.StatusCode, res.Header, body
}

func (e *env) getJSON(path string, destination any) {
	e.t.Helper()

	status, _, body := e.get(path, e.admin)
	if status != http.StatusOK {
		e.t.Fatalf("GET %s: %d %s", path, status, body)
	}

	if err := json.Unmarshal(body, destination); err != nil {
		e.t.Fatalf("GET %s: %v: %s", path, err, body)
	}
}

func TestMonitorEndToEnd(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	// Dos muestras: la segunda trae tasas calculadas contra la primera.
	for range 2 {
		if err := e.collector.CollectSamples(ctx); err != nil {
			t.Fatalf("collect samples: %v", err)
		}
	}

	// Leer los logs dos veces no duplica lineas.
	for range 2 {
		if err := e.collector.CollectLogs(ctx); err != nil {
			t.Fatalf("collect logs: %v", err)
		}
	}

	if err := e.collector.ArchiveLogs(ctx); err != nil {
		t.Fatalf("archive: %v", err)
	}

	// Solo el administrador consulta el monitoreo.
	for _, path := range []string{"/api/v1/manage/system/overview", "/api/v1/manage/system/logs"} {
		if status, _, _ := e.get(path, e.support); status != http.StatusForbidden {
			t.Errorf("%s as support: %d", path, status)
		}

		if status, _, _ := e.get(path, ""); status != http.StatusUnauthorized {
			t.Errorf("%s without token: %d", path, status)
		}
	}

	var overview application.Overview

	e.getJSON("/api/v1/manage/system/overview", &overview)

	if overview.Host.CPUs != 4 || len(overview.Containers) != 2 {
		t.Fatalf("overview: %+v", overview)
	}

	content, redis := overview.Containers[0], overview.Containers[1]

	if content.Name != "content" || content.ContainerID != "aaaaaaaaaaaa" || content.Health == nil || *content.Health != "healthy" || content.RestartCount != 1 {
		t.Errorf("content status: %+v", content)
	}

	if content.Usage == nil || content.Usage.CPUPercent != 30 || content.Usage.MemoryPercent == nil ||
		content.Usage.NetRxBps == nil || *content.Usage.NetRxBps != 100 || *content.Usage.NetTxBps != 0 {
		t.Errorf("content usage: %+v", content.Usage)
	}

	if redis.Name != "redis" || redis.State != "exited" || redis.Usage != nil {
		t.Errorf("a stopped container has no usage: %+v", redis)
	}

	// Serie del ultimo cuarto de hora con tramos de 1 minuto.
	var series application.Series

	e.getJSON("/api/v1/manage/system/containers/content/metrics?step=1m&from="+
		time.Now().Add(-15*time.Minute).UTC().Format(time.RFC3339), &series)

	samples := 0
	for _, point := range series.Points {
		samples += point.Samples
	}

	if series.Step != "1m0s" || samples != 2 {
		t.Errorf("series: %+v", series)
	}

	if status, _, body := e.get("/api/v1/manage/system/containers/vikunja/metrics", e.admin); status != http.StatusNotFound {
		t.Errorf("unknown container: %d %s", status, body)
	}

	// Logs: tres lineas, la mas reciente primero, con el nivel deducido.
	var logs application.LogPage

	e.getJSON("/api/v1/manage/system/logs?from="+time.Now().Add(-3*time.Hour).UTC().Format(time.RFC3339), &logs)

	if len(logs.Items) != 3 || logs.Items[0].Level != application.LevelWarn || logs.NextBeforeID != nil {
		t.Fatalf("logs: %+v", logs)
	}

	// Filtro por nivel y paginacion.
	var errors application.LogPage

	e.getJSON("/api/v1/manage/system/logs?container=content&level=error&from="+time.Now().Add(-3*time.Hour).UTC().Format(time.RFC3339), &errors)

	if len(errors.Items) != 1 || errors.Items[0].Stream != "stderr" || !strings.Contains(errors.Items[0].Message, "internal error") {
		t.Errorf("error logs: %+v", errors)
	}

	var first application.LogPage

	e.getJSON("/api/v1/manage/system/logs?limit=2&from="+time.Now().Add(-3*time.Hour).UTC().Format(time.RFC3339), &first)

	if len(first.Items) != 2 || first.NextBeforeID == nil {
		t.Fatalf("first page: %+v", first)
	}

	var second application.LogPage

	e.getJSON(fmt.Sprintf("/api/v1/manage/system/logs?limit=2&before_id=%d&from=%s", *first.NextBeforeID,
		time.Now().Add(-3*time.Hour).UTC().Format(time.RFC3339)), &second)

	if len(second.Items) != 1 || second.NextBeforeID != nil {
		t.Errorf("second page: %+v", second)
	}

	var search application.LogPage

	e.getJSON("/api/v1/manage/system/logs?q=JWKS&from="+time.Now().Add(-3*time.Hour).UTC().Format(time.RFC3339), &search)

	if len(search.Items) != 1 {
		t.Errorf("search: %+v", search)
	}

	// La hora completa de hace dos horas se archivo; la actual no.
	var files struct {
		Items []application.LogFile `json:"items"`
		Total int                   `json:"total"`
	}

	e.getJSON("/api/v1/manage/system/logs/files?container=content", &files)

	if files.Total != 1 || files.Items[0].Lines != 2 {
		t.Fatalf("files: %+v", files)
	}

	status, header, body := e.get("/api/v1/manage/system/logs/files/"+files.Items[0].ID.String()+"/download", e.admin)
	if status != http.StatusOK || header.Get("Content-Type") != "application/gzip" ||
		!strings.Contains(header.Get("Content-Disposition"), files.Items[0].Container+"-") {
		t.Fatalf("download: %d %v", status, header)
	}

	reader, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}

	plain, _ := io.ReadAll(reader)
	if lines := strings.Split(strings.TrimSpace(string(plain)), "\n"); len(lines) != 2 || !strings.Contains(lines[1], `"level":"error"`) {
		t.Errorf("archived file: %s", plain)
	}

	// Archivar de nuevo no repite el archivo.
	if err := e.collector.ArchiveLogs(ctx); err != nil || len(e.store.objects) != 1 {
		t.Errorf("second archive: %v %d", err, len(e.store.objects))
	}

	// Estado de PostgreSQL (la base de pruebas) y de Redis.
	var database application.DatabaseStats

	e.getJSON("/api/v1/manage/system/database", &database)

	if database.Version == "" || database.MaxConnections == 0 || len(database.Databases) == 0 {
		t.Errorf("database: %+v", database)
	}

	var cache application.CacheStats

	e.getJSON("/api/v1/manage/system/cache", &cache)

	if cache.HitRatio == nil || *cache.HitRatio != 0.75 {
		t.Errorf("cache: %+v", cache)
	}

	// Validaciones.
	for path, code := range map[string]string{
		"/api/v1/manage/system/logs?level=fatal":                             "invalid_level",
		"/api/v1/manage/system/logs?stream=both":                             "invalid_stream",
		"/api/v1/manage/system/logs?container=../etc":                        "invalid_container",
		"/api/v1/manage/system/logs?container=no-existe":                     "invalid_container",
		"/api/v1/manage/system/logs?from=ayer":                               "invalid_from",
		"/api/v1/manage/system/logs?limit=abc":                               "invalid_limit",
		"/api/v1/manage/system/logs?before_id=abc":                           "invalid_before_id",
		"/api/v1/manage/system/logs/files?offset=abc":                        "invalid_offset",
		"/api/v1/manage/system/logs?from=2020-01-01T00:00:00Z":               "range_too_long",
		"/api/v1/manage/system/containers/content/metrics?step=1s":           "invalid_step",
		"/api/v1/manage/system/logs/files/no-es-uuid/download":               "invalid_id",
		"/api/v1/manage/system/logs/files/" + uuid.NewString() + "/download": "log_file_not_found",
	} {
		status, _, body := e.get(path, e.admin)

		var parsed struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}

		_ = json.Unmarshal(body, &parsed)

		if status < 400 || parsed.Error.Code != code {
			t.Errorf("%s: %d %s", path, status, body)
		}
	}

	// Los valores de paginacion negativos se acotan (como 0), no se rechazan.
	for _, path := range []string{
		"/api/v1/manage/system/logs?limit=-1",
		"/api/v1/manage/system/logs?before_id=-5",
		"/api/v1/manage/system/logs/files?limit=-1&offset=-1",
	} {
		if status, _, body := e.get(path, e.admin); status != http.StatusOK {
			t.Errorf("%s: %d %s", path, status, body)
		}
	}

	// La retencion borra lo vencido: con retencion cero de archivos, el archivo se va.
	retention := application.NewCollector(e.docker, e.repo, e.store,
		application.CollectorConfig{LogFileRetention: time.Nanosecond})
	if err := retention.ApplyRetention(ctx); err != nil || len(e.store.objects) != 0 {
		t.Errorf("retention: %v %d", err, len(e.store.objects))
	}
}
