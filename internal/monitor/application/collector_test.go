package application

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AlexCream/go-monitoring-service/internal/docker"
	"github.com/google/uuid"
)

type collectorDeps struct {
	docker *fakeDocker
	repo   *fakeRepo
	store  *fakeStore
}

func newTestCollector(config CollectorConfig) (*Collector, collectorDeps) {
	deps := collectorDeps{docker: newFakeDocker(), repo: newFakeRepo(), store: newFakeStore()}

	c := NewCollector(deps.docker, deps.repo, deps.store, config)
	c.now = func() time.Time { return fixedNow }

	return c, deps
}

func TestCollectorConfigPorDefecto(t *testing.T) {
	got := CollectorConfig{}.withDefaults()

	if got.SampleInterval != 30*time.Second || got.LogInterval != 15*time.Second || got.ArchiveInterval != 5*time.Minute ||
		got.LogFileRetention != 90*24*time.Hour || got.MaxLinesPerPull != 5000 || got.InitialLogWindow != time.Hour {
		t.Fatalf("defaults = %+v", got)
	}

	custom := CollectorConfig{
		SampleInterval: 1, LogInterval: 2, ArchiveInterval: 3, MetricsRetention: 4,
		LogDBRetention: 5, LogFileRetention: 6, MaxLinesPerPull: 7, InitialLogWindow: 8,
	}

	if custom.withDefaults() != custom {
		t.Fatal("no debe cambiar valores ya definidos")
	}
}

func TestCollectSamplesCalculaTasas(t *testing.T) {
	c, deps := newTestCollector(CollectorConfig{})
	t0 := fixedNow.Add(-time.Minute)

	deps.docker.containers = []docker.Container{
		{ID: "a", Service: "content", State: "running"},
		{ID: "b", Service: "identity", State: "exited"},
	}
	deps.docker.usage["a"] = &docker.Usage{Read: t0, CPUPercent: 12.5, MemoryBytes: 100, MemoryLimit: 1000, PIDs: 7, NetRx: 1000, NetTx: 500, BlockRead: 0, BlockWrite: 100}

	if err := c.CollectSamples(context.Background()); err != nil {
		t.Fatal(err)
	}

	first := deps.repo.inserted[0]
	if len(first) != 1 || first[0].Container != "content" || first[0].CPUPercent != 12.5 || first[0].PIDs != 7 {
		t.Fatalf("primera muestra = %+v", first)
	}

	if first[0].NetRxBps != nil {
		t.Error("la primera muestra no debe tener tasas")
	}

	// 10 s despues: las tasas son la diferencia entre lecturas dividida entre 10.
	deps.docker.usage["a"] = &docker.Usage{Read: t0.Add(10 * time.Second), NetRx: 3000, NetTx: 400, BlockRead: 50, BlockWrite: 100}

	if err := c.CollectSamples(context.Background()); err != nil {
		t.Fatal(err)
	}

	second := deps.repo.inserted[1][0]
	if second.NetRxBps == nil || *second.NetRxBps != 200 {
		t.Errorf("NetRxBps = %v, se esperaba 200", second.NetRxBps)
	}

	if second.NetTxBps != nil {
		t.Error("un contador que baja (reinicio) no debe dar tasa")
	}

	if *second.BlockReadBps != 5 || *second.BlockWriteBps != 0 {
		t.Errorf("block = %v / %v", *second.BlockReadBps, *second.BlockWriteBps)
	}

	// Misma hora de lectura: sin tasas para no dividir entre cero.
	if err := c.CollectSamples(context.Background()); err != nil {
		t.Fatal(err)
	}

	if third := deps.repo.inserted[2][0]; third.NetRxBps != nil {
		t.Error("con 0 s entre lecturas no debe haber tasa")
	}
}

func TestCollectSamplesHoraDeLectura(t *testing.T) {
	c, deps := newTestCollector(CollectorConfig{})
	deps.docker.containers = []docker.Container{{ID: "a", Service: "content", State: "running"}}
	deps.docker.usage["a"] = &docker.Usage{} // Docker sin hora de lectura

	if err := c.CollectSamples(context.Background()); err != nil {
		t.Fatal(err)
	}

	if got := deps.repo.inserted[0][0].SampledAt; !got.Equal(fixedNow) {
		t.Errorf("SampledAt = %v, se esperaba la hora actual", got)
	}
}

func TestCollectSamplesOlvidaContenedoresQueYaNoEstan(t *testing.T) {
	c, deps := newTestCollector(CollectorConfig{})
	deps.docker.containers = []docker.Container{{ID: "a", Service: "content", State: "running"}}
	deps.docker.usage["a"] = &docker.Usage{Read: fixedNow}

	_ = c.CollectSamples(context.Background())

	deps.docker.containers = nil

	if err := c.CollectSamples(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(c.previous) != 0 {
		t.Errorf("previous = %v", c.previous)
	}

	if len(deps.repo.inserted) != 1 {
		t.Error("sin muestras no debe escribir en la base")
	}
}

func TestCollectSamplesErrores(t *testing.T) {
	c, deps := newTestCollector(CollectorConfig{})
	deps.docker.fail["Containers"] = errFake

	if err := c.CollectSamples(context.Background()); !errors.Is(err, errFake) {
		t.Errorf("Containers: %v", err)
	}

	c, deps = newTestCollector(CollectorConfig{})
	deps.docker.containers = []docker.Container{
		{ID: "gone", Service: "a", State: "running"},
		{ID: "bad", Service: "b", State: "running"},
		{ID: "ok", Service: "c", State: "running"},
	}
	deps.docker.usageErr["gone"] = docker.ErrNotFound
	deps.docker.usageErr["bad"] = errFake
	deps.docker.usage["ok"] = &docker.Usage{Read: fixedNow}

	if err := c.CollectSamples(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(deps.repo.inserted[0]) != 1 || deps.repo.inserted[0][0].Container != "c" {
		t.Errorf("un contenedor con error no debe impedir los demas: %+v", deps.repo.inserted)
	}

	deps.repo.fail["InsertSamples"] = errFake
	if err := c.CollectSamples(context.Background()); !errors.Is(err, errFake) {
		t.Errorf("InsertSamples: %v", err)
	}
}

func TestCollectLogs(t *testing.T) {
	c, deps := newTestCollector(CollectorConfig{InitialLogWindow: 2 * time.Hour})
	cursor := fixedNow.Add(-10 * time.Minute)

	deps.docker.containers = []docker.Container{
		{ID: "a", Service: "content"},  // con cursor
		{ID: "b", Service: "identity"}, // primera vez
		{ID: "c", Service: "gone"},     // desaparecio al inspeccionar
		{ID: "d", Service: "broken"},   // error al leer logs
		{ID: "e", Service: "quiet"},    // sin lineas nuevas
		{ID: "f", Service: "bad"},      // error al inspeccionar
		{ID: "g", Service: "vanished"}, // desaparecio al leer logs
	}
	deps.repo.cursors = map[string]time.Time{"content": cursor}
	deps.docker.detailErr["c"] = docker.ErrNotFound
	deps.docker.detailErr["f"] = errFake
	deps.docker.logsErr["d"] = errFake
	deps.docker.logsErr["g"] = docker.ErrNotFound

	deps.docker.logs["a"] = []docker.LogEntry{
		{Time: cursor, Stream: "stdout", Message: "INFO ya guardada"},
		{Time: cursor.Add(1500 * time.Nanosecond), Stream: "stderr", Message: "ERROR nueva"},
		{Time: cursor.Add(time.Second), Stream: "stdout", Message: "WARN mas nueva"},
	}
	deps.docker.logs["b"] = []docker.LogEntry{{Time: fixedNow, Message: "hola"}}

	if err := c.CollectLogs(context.Background()); err != nil {
		t.Fatal(err)
	}

	got := deps.repo.loggedLines["content"]
	if len(got) != 2 {
		t.Fatalf("lineas de content = %+v, se esperaban las 2 posteriores al cursor", got)
	}

	if got[0].Level != LevelError || got[0].Stream != "stderr" || got[1].Level != LevelWarn {
		t.Errorf("niveles = %+v", got)
	}

	if got[0].LoggedAt.Nanosecond()%1000 != 0 {
		t.Error("la hora debe truncarse a microsegundos")
	}

	if !deps.repo.logCursor["content"].Equal(cursor.Add(time.Second)) {
		t.Errorf("cursor = %v", deps.repo.logCursor["content"])
	}

	if since := deps.docker.logsSince["b"]; !since.Equal(fixedNow.Add(-2 * time.Hour)) {
		t.Errorf("primera lectura desde %v, se esperaba InitialLogWindow antes", since)
	}

	if len(deps.repo.loggedLines["identity"]) != 1 || len(deps.repo.loggedLines["quiet"]) != 0 {
		t.Errorf("lineas = %+v", deps.repo.loggedLines)
	}
}

func TestCollectLogsErrores(t *testing.T) {
	c, deps := newTestCollector(CollectorConfig{})
	deps.docker.fail["Containers"] = errFake

	if err := c.CollectLogs(context.Background()); !errors.Is(err, errFake) {
		t.Errorf("Containers: %v", err)
	}

	c, deps = newTestCollector(CollectorConfig{})
	deps.repo.fail["LogCursors"] = errFake

	if err := c.CollectLogs(context.Background()); !errors.Is(err, errFake) {
		t.Errorf("LogCursors: %v", err)
	}
}

func TestArchiveLogs(t *testing.T) {
	c, deps := newTestCollector(CollectorConfig{})
	hour := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)

	deps.repo.pending = []PendingHour{{Container: "content", Start: hour}, {Container: "empty", Start: hour}}
	deps.repo.hourLines["content"] = []LogLine{
		{LoggedAt: hour.Add(time.Minute), Stream: "stdout", Level: LevelInfo, Message: "<b>uno</b>"},
		{LoggedAt: hour.Add(2 * time.Minute), Stream: "stderr", Level: LevelError, Message: "dos"},
	}

	if err := c.ArchiveLogs(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(deps.repo.files) != 1 {
		t.Fatalf("archivos = %+v (una hora sin lineas no genera archivo)", deps.repo.files)
	}

	file := deps.repo.files[0]
	wantKey := "content/2026/11/16/content-20261116T09Z.jsonl.gz"

	if file.ObjectKey != wantKey || file.Lines != 2 || !file.PeriodEnd.Equal(hour.Add(time.Hour)) {
		t.Errorf("file = %+v", file)
	}

	if deps.store.types[wantKey] != "application/gzip" || file.SizeBytes != int64(len(deps.store.objects[wantKey])) {
		t.Errorf("objeto guardado: tipo %q, %d bytes", deps.store.types[wantKey], len(deps.store.objects[wantKey]))
	}

	reader, err := gzip.NewReader(bytes.NewReader(deps.store.objects[wantKey]))
	if err != nil {
		t.Fatal(err)
	}

	var lines []archivedLine

	scanner := bufio.NewScanner(reader)
	for i := 0; scanner.Scan(); i++ {
		if i == 0 && !bytes.Contains(scanner.Bytes(), []byte(`"message":"<b>uno</b>"`)) {
			t.Errorf("el JSON no debe escapar HTML: %s", scanner.Bytes())
		}

		var line archivedLine
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatal(err)
		}

		lines = append(lines, line)
	}

	if len(lines) != 2 || lines[0].Message != "<b>uno</b>" || lines[1].Level != LevelError {
		t.Errorf("contenido = %+v", lines)
	}
}

func TestArchiveLogsErrores(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(collectorDeps)
	}{
		{"PendingHours", func(d collectorDeps) { d.repo.fail["PendingHours"] = errFake }},
		{"HourLines", func(d collectorDeps) { d.repo.fail["HourLines"] = errFake }},
		{"Put", func(d collectorDeps) { d.store.fail["Put"] = errFake }},
		{"InsertLogFile", func(d collectorDeps) { d.repo.fail["InsertLogFile"] = errFake }},
	} {
		c, deps := newTestCollector(CollectorConfig{})
		deps.repo.pending = []PendingHour{{Container: "content", Start: fixedNow.Truncate(time.Hour)}}
		deps.repo.hourLines["content"] = []LogLine{{Message: "x"}}
		tc.setup(deps)

		if err := c.ArchiveLogs(context.Background()); !errors.Is(err, errFake) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
}

func TestApplyRetention(t *testing.T) {
	c, deps := newTestCollector(CollectorConfig{MetricsRetention: 24 * time.Hour, LogDBRetention: time.Hour})
	a, b, z := uuid.New(), uuid.New(), uuid.New()

	deps.repo.expired = [][]LogFile{
		{{ID: a, ObjectKey: "k/a"}, {ID: b, ObjectKey: "k/b"}},
		{{ID: z, ObjectKey: "k/z"}},
	}

	if err := c.ApplyRetention(context.Background()); err != nil {
		t.Fatal(err)
	}

	if !deps.repo.purgedWith[0].Equal(fixedNow.Add(-24*time.Hour)) || !deps.repo.purgedWith[1].Equal(fixedNow.Add(-time.Hour)) {
		t.Errorf("Purge con %v", deps.repo.purgedWith)
	}

	if len(deps.repo.deleted) != 3 || len(deps.store.deleted) != 3 {
		t.Errorf("borrados: base %v, almacenamiento %v", deps.repo.deleted, deps.store.deleted)
	}
}

func TestApplyRetentionErrores(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(collectorDeps)
	}{
		{"Purge", func(d collectorDeps) { d.repo.fail["Purge"] = errFake }},
		{"ExpiredLogFiles", func(d collectorDeps) { d.repo.fail["ExpiredLogFiles"] = errFake }},
		{"Delete", func(d collectorDeps) { d.store.fail["Delete"] = errFake }},
		{"DeleteLogFile", func(d collectorDeps) { d.repo.fail["DeleteLogFile"] = errFake }},
	} {
		c, deps := newTestCollector(CollectorConfig{})
		deps.repo.expired = [][]LogFile{{{ID: uuid.New(), ObjectKey: "k"}}}
		tc.setup(deps)

		if err := c.ApplyRetention(context.Background()); !errors.Is(err, errFake) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
}

// countingDocker cuenta las vueltas de la recoleccion de muestras.
type countingDocker struct {
	*fakeDocker
	calls atomic.Int32
}

func (d *countingDocker) Containers(ctx context.Context) ([]docker.Container, error) {
	d.calls.Add(1)

	return d.fakeDocker.Containers(ctx)
}

// Run repite las tareas en su intervalo, tolera sus fallos y termina al cancelar.
func TestRunRepiteYTerminaAlCancelar(t *testing.T) {
	dockerAPI := &countingDocker{fakeDocker: newFakeDocker()}
	dockerAPI.fail["Containers"] = errFake // cada vuelta falla y se registra en el log

	c := NewCollector(dockerAPI, newFakeRepo(), newFakeStore(), CollectorConfig{
		SampleInterval: time.Millisecond, LogInterval: time.Millisecond, ArchiveInterval: time.Millisecond,
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		c.Run(ctx)
		close(done)
	}()

	deadline := time.After(5 * time.Second)
	for dockerAPI.calls.Load() < 6 {
		select {
		case <-deadline:
			t.Fatalf("solo %d vueltas en 5 s", dockerAPI.calls.Load())
		case <-time.After(5 * time.Millisecond):
		}
	}

	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run no termino al cancelar el contexto")
	}
}
