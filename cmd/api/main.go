// Servicio de monitoreo de TurismoApp: recolecta el consumo de recursos y los logs de los
// contenedores del proyecto y los ofrece al panel de administracion (a traves del servicio
// de contenido). No publica puerto hacia fuera.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	// Incluye la base de zonas horarias en el binario: no depende de la imagen.
	_ "time/tzdata"

	"github.com/AlexCream/go-monitoring-service/internal/app"
	"github.com/AlexCream/go-monitoring-service/internal/auth"
	"github.com/AlexCream/go-monitoring-service/internal/docker"
	"github.com/AlexCream/go-monitoring-service/internal/infrastructure/dbmigrate"
	"github.com/AlexCream/go-monitoring-service/internal/infrastructure/objectstore"
	"github.com/AlexCream/go-monitoring-service/internal/infrastructure/postgres"
	redisprobe "github.com/AlexCream/go-monitoring-service/internal/infrastructure/redis"
	"github.com/AlexCream/go-monitoring-service/internal/logging"
	"github.com/AlexCream/go-monitoring-service/internal/monitor/application"
	goredis "github.com/redis/go-redis/v9"
)

func main() {
	logging.Setup()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		fatal("DATABASE_URL is not defined")
	}

	// AUTO_MIGRATE=true aplica las migraciones pendientes al arrancar.
	if envBool("AUTO_MIGRATE", false) {
		version, applied, err := dbmigrate.Up(databaseURL)
		if err != nil {
			fatalf("auto migrate: %v", err)
		}

		infof("migrations up to date (version %d, applied now: %t)", version, applied)
	}

	pool, err := postgres.NewPool(ctx, databaseURL)
	if err != nil {
		fatal(err)
	}

	defer pool.Close()

	dockerAPI, err := docker.New(
		envOrDefault("DOCKER_HOST", "tcp://turismoapp-docker-proxy:2375"),
		envOrDefault("COMPOSE_PROJECT", "turismoapp-infra"),
	)
	if err != nil {
		fatalf("invalid DOCKER_HOST: %v", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	if err := dockerAPI.Ping(pingCtx); err != nil {
		// Sin Docker el monitor arranca igual: reintenta en cada vuelta de la recoleccion.
		warnf("WARNING: docker API is not reachable: %v", err)
	}
	cancel()

	store := newObjectStore(ctx)

	redisClient := goredis.NewClient(&goredis.Options{
		Addr:     envOrDefault("REDIS_ADDR", "127.0.0.1:50301"),
		Password: os.Getenv("REDIS_PASSWORD"),
	})
	defer redisClient.Close()

	collectorConfig := application.CollectorConfig{
		SampleInterval:   envDuration("MONITOR_SAMPLE_INTERVAL", "30s"),
		LogInterval:      envDuration("MONITOR_LOG_INTERVAL", "15s"),
		ArchiveInterval:  envDuration("MONITOR_ARCHIVE_INTERVAL", "5m"),
		MetricsRetention: envDuration("MONITOR_METRICS_RETENTION", "720h"),
		LogDBRetention:   envDuration("MONITOR_LOG_DB_RETENTION", "168h"),
		LogFileRetention: envDuration("MONITOR_LOG_FILE_RETENTION", "2160h"),
		MaxLinesPerPull:  envInt("MONITOR_MAX_LINES_PER_PULL", 5000),
	}

	repo := postgres.NewMonitorRepository(pool)

	collector := application.NewCollector(dockerAPI, repo, store, collectorConfig)

	service := application.NewService(dockerAPI, repo, store,
		postgres.NewDatabaseProbe(pool), redisprobe.NewProbe(redisClient),
		application.ServiceConfig{
			MetricsRetention: collectorConfig.MetricsRetention,
			LogDBRetention:   collectorConfig.LogDBRetention,
			SampleInterval:   collectorConfig.SampleInterval,
		})

	verifier := auth.NewVerifier(auth.VerifierConfig{
		JWKSURL: envOrDefault("IDENTITY_JWKS_URL", "http://turismoapp-identity:50310/.well-known/jwks.json"),
		Issuer:  envOrDefault("JWT_ISSUER", "turismoapp-api"),
		Leeway:  envDuration("JWT_LEEWAY", "5s"),
	})

	server := &http.Server{
		Addr:              ":" + envOrDefault("PORT", "50312"),
		Handler:           logging.Middleware(app.NewHandler(app.Deps{Pool: pool, Service: service, Verifier: verifier, Docker: dockerAPI})),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		// Descargar un archivo de log grande puede tardar.
		WriteTimeout: 5 * time.Minute,
		IdleTimeout:  60 * time.Second,
	}

	collectorDone := make(chan struct{})

	go func() {
		defer close(collectorDone)

		collector.Run(ctx)
	}()

	go func() {
		<-ctx.Done()

		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if err := server.Shutdown(shutdownCtx); err != nil {
			infof("server shutdown: %v", err)
		}
	}()

	infof("TurismoApp monitor listening on %s", server.Addr)

	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fatal(err)
	}

	<-collectorDone

	info("TurismoApp monitor stopped")
}

// newObjectStore conecta con el bucket privado de logs y lo crea si no existe. Si el
// almacenamiento no responde, el monitor arranca igual y archiva cuando vuelva.
func newObjectStore(ctx context.Context) *objectstore.Store {
	endpoint := os.Getenv("OBJECT_STORE_ENDPOINT")
	if endpoint == "" {
		fatal("OBJECT_STORE_ENDPOINT is not defined")
	}

	store, err := objectstore.New(objectstore.Config{
		Endpoint:  endpoint,
		AccessKey: os.Getenv("OBJECT_STORE_ACCESS_KEY"),
		SecretKey: os.Getenv("OBJECT_STORE_SECRET_KEY"),
		UseSSL:    envBool("OBJECT_STORE_USE_SSL", false),
		Bucket:    envOrDefault("OBJECT_STORE_BUCKET", "turismoapp-logs"),
		Region:    os.Getenv("OBJECT_STORE_REGION"),
	})
	if err != nil {
		fatal(err)
	}

	bucketCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	if err := store.EnsureBucket(bucketCtx); err != nil {
		warnf("WARNING: log bucket is not ready: %v", err)
	}

	return store
}

// Ayudantes de registro del arranque: todo sale en JSON por slog (DEF-044-06-09).

func info(args ...any) { slog.Info(strings.TrimSpace(fmt.Sprint(args...))) }

func infof(format string, args ...any) { slog.Info(fmt.Sprintf(format, args...)) }

func warn(args ...any) { slog.Warn(strings.TrimSpace(fmt.Sprint(args...))) }

func warnf(format string, args ...any) { slog.Warn(fmt.Sprintf(format, args...)) }

func fatal(args ...any) {
	slog.Error(strings.TrimSpace(fmt.Sprint(args...)))
	os.Exit(1)
}

func fatalf(format string, args ...any) {
	slog.Error(fmt.Sprintf(format, args...))
	os.Exit(1)
}
