// Package app arma el servicio de monitoreo: conecta el repositorio, la API de Docker, las
// sondas y los handlers HTTP. Esta separado de main para poder levantarlo en las pruebas
// con dobles de Docker y del almacenamiento.
package app

import (
	"context"
	"net/http"
	"time"

	"github.com/AlexCream/go-monitoring-service/internal/auth"
	"github.com/AlexCream/go-monitoring-service/internal/httpx"
	"github.com/AlexCream/go-monitoring-service/internal/middleware"
	"github.com/AlexCream/go-monitoring-service/internal/monitor/application"
	monitorhttp "github.com/AlexCream/go-monitoring-service/internal/monitor/transport/http"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps son las piezas del servicio ya construidas.
type Deps struct {
	Pool     *pgxpool.Pool
	Service  *application.Service
	Verifier middleware.TokenVerifier
	// Docker se usa solo en /health/details (opcional: sin el se informa como caido).
	Docker Pinger
}

// NewHandler devuelve el servicio HTTP completo.
func NewHandler(deps Deps) http.Handler {
	requireAdmin := func(next http.Handler) http.Handler {
		return middleware.RequireAuth(deps.Verifier)(middleware.RequireRole(auth.RoleAdministrator)(next))
	}

	mux := http.NewServeMux()

	// /health solo depende de la base: si Docker no responde, el monitor sigue en pie y
	// las consultas lo informan con 503 docker_unavailable.
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		if err := deps.Pool.Ping(ctx); err != nil {
			httpx.WriteError(w, http.StatusServiceUnavailable, "database_unavailable", "Database unavailable")

			return
		}

		w.WriteHeader(http.StatusOK)
	})

	// /health/details informa del estado de cada dependencia; sin autenticacion, pues el
	// servicio solo vive en la red interna. Docker no es critico para el monitor.
	mux.HandleFunc("GET /health/details", healthDetailsHandler([]healthCheck{
		{name: "database", critical: true, pinger: deps.Pool},
		{name: "docker", critical: false, pinger: deps.Docker},
	}, time.Now))

	monitorhttp.NewHandler(deps.Service).RegisterRoutes(mux, requireAdmin)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}
