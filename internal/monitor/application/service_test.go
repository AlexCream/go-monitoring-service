package application

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/AlexCream/go-monitoring-service/internal/docker"
	"github.com/AlexCream/go-monitoring-service/internal/page"
	"github.com/google/uuid"
)

var fixedNow = time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)

type serviceDeps struct {
	docker *fakeDocker
	repo   *fakeRepo
	store  *fakeStore
}

func newTestService(config ServiceConfig) (*Service, serviceDeps) {
	deps := serviceDeps{docker: newFakeDocker(), repo: newFakeRepo(), store: newFakeStore()}

	db := fakeProbe[DatabaseStats]{stats: &DatabaseStats{Version: "17"}}
	cache := fakeProbe[CacheStats]{stats: &CacheStats{Version: "8"}}

	s := NewService(deps.docker, deps.repo, deps.store, db, cache, config)
	s.now = func() time.Time { return fixedNow }

	return s, deps
}

func TestNewServiceAplicaValoresPorDefecto(t *testing.T) {
	s, _ := newTestService(ServiceConfig{})

	if s.config.MetricsRetention != 30*24*time.Hour || s.config.LogDBRetention != 7*24*time.Hour || s.config.SampleInterval != 30*time.Second {
		t.Fatalf("config = %+v", s.config)
	}

	custom := ServiceConfig{MetricsRetention: time.Hour, LogDBRetention: 2 * time.Hour, SampleInterval: 10 * time.Second}

	if s, _ := newTestService(custom); s.config != custom {
		t.Fatalf("config personalizada = %+v", s.config)
	}
}

func TestOverview(t *testing.T) {
	s, deps := newTestService(ServiceConfig{})
	started := fixedNow.Add(-time.Hour)

	deps.docker.info = docker.Info{CPUs: 4, MemoryBytes: 8 << 30, ServerVersion: "29.0", OperatingSystem: "Ubuntu", KernelVersion: "6.8"}
	deps.docker.containers = []docker.Container{
		{ID: "ffffffffffff0000", Service: "postgres", Image: "postgis", State: "running"},
		{ID: "aaaa", Service: "content", Image: "content", State: "running"},
		{ID: "bbbb", Service: "identity", Image: "identity", State: "exited"},
		{ID: "cccc", Service: "redis", Image: "redis", State: "running"},
	}
	deps.docker.details["aaaa"] = &docker.Details{Health: "healthy", StartedAt: &started, RestartCount: 2}
	deps.docker.detailErr["bbbb"] = docker.ErrNotFound
	deps.docker.detailErr["cccc"] = errFake
	deps.repo.latest = map[string]Sample{
		"content":  {MemoryBytes: 50, MemoryLimit: 200},
		"identity": {MemoryBytes: 10, MemoryLimit: 100}, // detenido: no se muestra
		"redis":    {MemoryBytes: 10},                   // sin limite: sin porcentaje
	}

	out, err := s.Overview(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if !out.CollectedAt.Equal(fixedNow) || out.Host.CPUs != 4 || out.Host.DockerVersion != "29.0" || out.Host.KernelVersion != "6.8" {
		t.Errorf("cabecera = %+v", out)
	}

	names := []string{}
	for _, c := range out.Containers {
		names = append(names, c.Name)
	}

	if strings.Join(names, ",") != "content,identity,postgres,redis" {
		t.Fatalf("orden = %v", names)
	}

	content, identity, postgres, redis := out.Containers[0], out.Containers[1], out.Containers[2], out.Containers[3]

	if content.Health == nil || *content.Health != "healthy" || content.RestartCount != 2 || content.StartedAt == nil {
		t.Errorf("content = %+v", content)
	}

	if content.Usage == nil || content.Usage.MemoryPercent == nil || *content.Usage.MemoryPercent != 25 {
		t.Errorf("content.Usage = %+v", content.Usage)
	}

	if identity.Usage != nil || identity.Health != nil {
		t.Errorf("un contenedor detenido no debe mostrar consumo: %+v", identity)
	}

	if postgres.ContainerID != "ffffffffffff" {
		t.Errorf("ContainerID = %q, se esperaba el id corto", postgres.ContainerID)
	}

	if redis.Usage == nil || redis.Usage.MemoryPercent != nil {
		t.Errorf("redis.Usage = %+v", redis.Usage)
	}
}

func TestOverviewErrores(t *testing.T) {
	for _, method := range []string{"Info", "Containers"} {
		s, deps := newTestService(ServiceConfig{})
		deps.docker.fail[method] = errFake

		if _, err := s.Overview(context.Background()); !errors.Is(err, ErrDockerUnavailable) {
			t.Errorf("%s: err = %v", method, err)
		}
	}

	// Sin base del monitor el estado de los contenedores sigue llegando, sin consumo
	// (DEF-071-05-17).
	s, deps := newTestService(ServiceConfig{})
	deps.repo.fail["LatestSamples"] = errFake

	out, err := s.Overview(context.Background())
	if err != nil {
		t.Fatalf("LatestSamples: err = %v", err)
	}

	if !out.UsageUnavailable {
		t.Errorf("UsageUnavailable = false")
	}

	for _, c := range out.Containers {
		if c.Usage != nil {
			t.Errorf("%s: usage = %+v, se esperaba nil", c.Name, c.Usage)
		}
	}
}

func TestOverviewSinContenedoresDevuelveListaVacia(t *testing.T) {
	s, _ := newTestService(ServiceConfig{})

	out, err := s.Overview(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if out.Containers == nil {
		t.Fatal("Containers debe ser [] y no null")
	}
}

func TestTimeRange(t *testing.T) {
	s, _ := newTestService(ServiceConfig{})
	day := 24 * time.Hour

	start, end, err := s.TimeRange("", "", time.Hour, day)
	if err != nil || !end.Equal(fixedNow) || !start.Equal(fixedNow.Add(-time.Hour)) {
		t.Errorf("por defecto: %v %v %v", start, end, err)
	}

	start, end, err = s.TimeRange("2026-11-16T08:00:00-06:00", "2026-11-16T16:00:00Z", time.Hour, day)
	if err != nil || start.Location() != time.UTC || start.Hour() != 14 || end.Hour() != 16 {
		t.Errorf("con fechas: %v %v %v", start, end, err)
	}

	for _, tc := range []struct {
		from, to string
		want     error
	}{
		{"", "ayer", ErrInvalidTo},
		{"ayer", "", ErrInvalidFrom},
		{"2026-11-16T12:00:00Z", "2026-11-16T12:00:00Z", ErrInvalidRange},
		{"2026-11-16T13:00:00Z", "2026-11-16T12:00:00Z", ErrInvalidRange},
		{"2026-11-10T00:00:00Z", "2026-11-16T00:00:00Z", ErrRangeTooLong},
	} {
		if _, _, err := s.TimeRange(tc.from, tc.to, time.Hour, day); !errors.Is(err, tc.want) {
			t.Errorf("TimeRange(%q, %q) = %v, se esperaba %v", tc.from, tc.to, err, tc.want)
		}
	}
}

func TestMetricsRangeYLogsRange(t *testing.T) {
	s, _ := newTestService(ServiceConfig{MetricsRetention: 2 * time.Hour, LogDBRetention: 48 * time.Hour})

	start, _, err := s.MetricsRange("", "")
	if err != nil || !start.Equal(fixedNow.Add(-time.Hour)) {
		t.Errorf("MetricsRange: %v %v", start, err)
	}

	if _, _, err := s.MetricsRange("2026-11-16T09:00:00Z", ""); !errors.Is(err, ErrRangeTooLong) {
		t.Errorf("MetricsRange de 3 h con retencion de 2 h: %v", err)
	}

	start, _, err = s.LogsRange("", "")
	if err != nil || !start.Equal(fixedNow.Add(-24*time.Hour)) {
		t.Errorf("LogsRange: %v %v", start, err)
	}
}

func TestOptionalRange(t *testing.T) {
	start, end, err := OptionalRange("", "")
	if err != nil || !start.IsZero() || !end.IsZero() {
		t.Errorf("vacio: %v %v %v", start, end, err)
	}

	start, end, err = OptionalRange("2026-11-01T00:00:00Z", "2026-11-02T00:00:00+01:00")
	if err != nil || start.Day() != 1 || end.Hour() != 23 {
		t.Errorf("con fechas: %v %v %v", start, end, err)
	}

	if _, _, err := OptionalRange("x", ""); !errors.Is(err, ErrInvalidFrom) {
		t.Errorf("from invalido: %v", err)
	}

	if _, _, err := OptionalRange("", "x"); !errors.Is(err, ErrInvalidTo) {
		t.Errorf("to invalido: %v", err)
	}
}

func TestContainerSeries(t *testing.T) {
	s, deps := newTestService(ServiceConfig{SampleInterval: 30 * time.Second})
	deps.repo.hasSamples["content"] = true
	from := fixedNow.Add(-time.Hour)

	t.Run("step automatico deja como mucho 300 puntos", func(t *testing.T) {
		cases := []struct {
			window time.Duration
			want   time.Duration
		}{
			{time.Hour, 30 * time.Second},          // 120 puntos
			{6 * time.Hour, 2 * time.Minute},       // 180 puntos
			{30 * 24 * time.Hour, 6 * time.Hour},   // 120 puntos
			{400 * 24 * time.Hour, 24 * time.Hour}, // ninguno cabe: el mayor
		}

		for _, tc := range cases {
			out, err := s.ContainerSeries(context.Background(), "content", fixedNow.Add(-tc.window), fixedNow, "")
			if err != nil {
				t.Fatalf("%v: %v", tc.window, err)
			}

			if deps.repo.seriesStep != tc.want || out.Step != tc.want.String() {
				t.Errorf("ventana %v: step %v, se esperaba %v", tc.window, deps.repo.seriesStep, tc.want)
			}

			if out.Points == nil {
				t.Error("Points debe ser [] y no null")
			}
		}
	})

	t.Run("el step automatico no baja del intervalo de muestreo", func(t *testing.T) {
		slow, d := newTestService(ServiceConfig{SampleInterval: 5 * time.Minute})
		d.repo.hasSamples["content"] = true

		if _, err := slow.ContainerSeries(context.Background(), "content", from, fixedNow, ""); err != nil {
			t.Fatal(err)
		}

		if d.repo.seriesStep != 5*time.Minute {
			t.Errorf("step = %v", d.repo.seriesStep)
		}
	})

	t.Run("step explicito", func(t *testing.T) {
		deps.repo.points = []SeriesPoint{{Samples: 2}}

		out, err := s.ContainerSeries(context.Background(), "content", from, fixedNow, "5m")
		if err != nil || out.Step != "5m0s" || len(out.Points) != 1 || out.Container != "content" {
			t.Errorf("out = %+v, err = %v", out, err)
		}
	})

	for _, tc := range []struct {
		name, container, step string
		from                  time.Time
		want                  error
	}{
		{"nombre invalido", "Content!", "", from, ErrInvalidContainer},
		{"step ilegible", "content", "cinco", from, ErrInvalidStep},
		{"step menor a 10 s", "content", "5s", from, ErrInvalidStep},
		{"step mayor a 24 h", "content", "25h", from, ErrInvalidStep},
		{"mas de 5000 puntos", "content", "10s", fixedNow.Add(-24 * time.Hour), ErrInvalidStep},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.ContainerSeries(context.Background(), tc.container, tc.from, fixedNow, tc.step); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, se esperaba %v", err, tc.want)
			}
		})
	}

	t.Run("error del repositorio", func(t *testing.T) {
		deps.repo.fail["Series"] = errFake
		defer delete(deps.repo.fail, "Series")

		if _, err := s.ContainerSeries(context.Background(), "content", from, fixedNow, ""); !errors.Is(err, errFake) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestEnsureContainer(t *testing.T) {
	s, deps := newTestService(ServiceConfig{})
	from := fixedNow.Add(-time.Hour)
	deps.docker.containers = []docker.Container{{ID: "a", Service: "nuevo"}}

	// Sin historial pero en marcha: se acepta.
	if _, err := s.ContainerSeries(context.Background(), "nuevo", from, fixedNow, ""); err != nil {
		t.Errorf("contenedor sin historial: %v", err)
	}

	// Ni historial ni contenedor: 404.
	if _, err := s.ContainerSeries(context.Background(), "otro", from, fixedNow, ""); !errors.Is(err, ErrContainerNotFound) {
		t.Errorf("contenedor desconocido: %v", err)
	}

	deps.docker.fail["Containers"] = errFake
	if _, err := s.ContainerSeries(context.Background(), "otro", from, fixedNow, ""); !errors.Is(err, ErrDockerUnavailable) {
		t.Errorf("docker caido: %v", err)
	}

	deps.repo.fail["HasSamples"] = errFake
	if _, err := s.ContainerSeries(context.Background(), "otro", from, fixedNow, ""); !errors.Is(err, errFake) {
		t.Errorf("error al buscar historial: %v", err)
	}
}

func TestSondas(t *testing.T) {
	s, _ := newTestService(ServiceConfig{})

	if db, err := s.Database(context.Background()); err != nil || db.Version != "17" {
		t.Errorf("Database: %+v %v", db, err)
	}

	if cache, err := s.Cache(context.Background()); err != nil || cache.Version != "8" {
		t.Errorf("Cache: %+v %v", cache, err)
	}

	s.database = fakeProbe[DatabaseStats]{err: errFake}
	s.cache = fakeProbe[CacheStats]{err: errFake}

	if _, err := s.Database(context.Background()); !errors.Is(err, ErrProbeUnavailable) {
		t.Errorf("Database caida: %v", err)
	}

	if _, err := s.Cache(context.Background()); !errors.Is(err, ErrProbeUnavailable) {
		t.Errorf("Cache caida: %v", err)
	}
}

func TestLogs(t *testing.T) {
	s, deps := newTestService(ServiceConfig{})
	deps.docker.containers = []docker.Container{{ID: "a", Service: "content"}, {ID: "b", Service: "identity"}}

	t.Run("normaliza filtros y pide una linea de mas", func(t *testing.T) {
		out, err := s.Logs(context.Background(), LogQuery{
			Containers: " content, ,identity ", Levels: "ERROR,warn", Stream: "stderr", Query: "  timeout  ",
		})
		if err != nil {
			t.Fatal(err)
		}

		f := deps.repo.lastFilter
		if strings.Join(f.Containers, ",") != "content,identity" || strings.Join(f.Levels, ",") != "error,warn" {
			t.Errorf("filtro = %+v", f)
		}

		if f.Stream != "stderr" || f.Query != "timeout" || f.Limit != DefaultLogLimit+1 {
			t.Errorf("filtro = %+v", f)
		}

		if out.Items == nil || out.NextBeforeID != nil {
			t.Errorf("sin lineas: %+v", out)
		}
	})

	t.Run("limite maximo", func(t *testing.T) {
		if _, err := s.Logs(context.Background(), LogQuery{Limit: 10_000}); err != nil {
			t.Fatal(err)
		}

		if deps.repo.lastFilter.Limit != MaxLogLimit+1 {
			t.Errorf("Limit = %d", deps.repo.lastFilter.Limit)
		}
	})

	t.Run("paginacion", func(t *testing.T) {
		deps.repo.queryResult = []LogLine{{ID: 9}, {ID: 8}, {ID: 7}}
		defer func() { deps.repo.queryResult = nil }()

		out, err := s.Logs(context.Background(), LogQuery{Limit: 2})
		if err != nil {
			t.Fatal(err)
		}

		if len(out.Items) != 2 || out.NextBeforeID == nil || *out.NextBeforeID != 8 {
			t.Errorf("out = %+v", out)
		}

		out, _ = s.Logs(context.Background(), LogQuery{Limit: 3})
		if len(out.Items) != 3 || out.NextBeforeID != nil {
			t.Errorf("ultima pagina = %+v", out)
		}
	})

	for _, tc := range []struct {
		name string
		in   LogQuery
		want error
	}{
		{"contenedor invalido", LogQuery{Containers: "content,../etc"}, ErrInvalidContainer},
		{"nivel invalido", LogQuery{Levels: "info,critical"}, ErrInvalidLevel},
		{"stream invalido", LogQuery{Stream: "stdin"}, ErrInvalidStream},
		{"texto demasiado largo", LogQuery{Query: strings.Repeat("ñ", maxQueryLength+1)}, ErrInvalidQuery},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.Logs(context.Background(), tc.in); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, se esperaba %v", err, tc.want)
			}
		})
	}

	t.Run("servicio inexistente da invalid_container", func(t *testing.T) {
		if _, err := s.Logs(context.Background(), LogQuery{Containers: "content,no-existe"}); !errors.Is(err, ErrInvalidContainer) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("servicio con historial pero sin contenedor se acepta", func(t *testing.T) {
		deps.repo.hasSamples["viejo"] = true
		defer delete(deps.repo.hasSamples, "viejo")

		if _, err := s.Logs(context.Background(), LogQuery{Containers: "viejo"}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("Docker caido no bloquea la consulta", func(t *testing.T) {
		deps.docker.fail["Containers"] = errFake
		defer delete(deps.docker.fail, "Containers")

		if _, err := s.Logs(context.Background(), LogQuery{Containers: "no-existe"}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("error al consultar muestras", func(t *testing.T) {
		deps.repo.fail["HasSamples"] = errFake
		defer delete(deps.repo.fail, "HasSamples")

		if _, err := s.Logs(context.Background(), LogQuery{Containers: "content"}); !errors.Is(err, errFake) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("200 caracteres multibyte se aceptan", func(t *testing.T) {
		if _, err := s.Logs(context.Background(), LogQuery{Query: strings.Repeat("ñ", maxQueryLength)}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("error del repositorio", func(t *testing.T) {
		deps.repo.fail["QueryLogs"] = errFake
		defer delete(deps.repo.fail, "QueryLogs")

		if _, err := s.Logs(context.Background(), LogQuery{}); !errors.Is(err, errFake) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestLogFiles(t *testing.T) {
	s, deps := newTestService(ServiceConfig{})
	deps.repo.fileList = page.Result[LogFile]{Items: []LogFile{{Container: "content"}}}

	out, err := s.LogFiles(context.Background(), FileFilter{Container: "content", From: fixedNow.Add(-time.Hour), To: fixedNow}, page.Request{})
	if err != nil || len(out.Items) != 1 {
		t.Errorf("out = %+v, err = %v", out, err)
	}

	if _, err := s.LogFiles(context.Background(), FileFilter{Container: "BAD NAME"}, page.Request{}); !errors.Is(err, ErrInvalidContainer) {
		t.Errorf("contenedor invalido: %v", err)
	}

	if _, err := s.LogFiles(context.Background(), FileFilter{From: fixedNow, To: fixedNow}, page.Request{}); !errors.Is(err, ErrInvalidRange) {
		t.Errorf("rango invalido: %v", err)
	}
}

func TestOpenLogFile(t *testing.T) {
	s, deps := newTestService(ServiceConfig{})
	id := uuid.New()
	deps.repo.logFile = &LogFile{ID: id, ObjectKey: "content/x.jsonl.gz"}
	deps.store.objects["content/x.jsonl.gz"] = []byte("datos")

	file, body, err := s.OpenLogFile(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()

	data, _ := io.ReadAll(body)
	if file.ID != id || string(data) != "datos" {
		t.Errorf("file = %+v, body = %q", file, data)
	}

	deps.store.fail["Open"] = errFake
	if _, _, err := s.OpenLogFile(context.Background(), id); !errors.Is(err, errFake) {
		t.Errorf("fallo del almacenamiento: %v", err)
	}

	deps.repo.fail["GetLogFile"] = ErrLogFileNotFound
	if _, _, err := s.OpenLogFile(context.Background(), id); !errors.Is(err, ErrLogFileNotFound) {
		t.Errorf("archivo inexistente: %v", err)
	}
}
