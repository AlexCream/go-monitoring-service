package app

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// healthCheckTimeout es el tiempo maximo de cada comprobacion de /health/details.
const healthCheckTimeout = 2 * time.Second

// Pinger es una dependencia que se puede comprobar con una llamada barata.
type Pinger interface {
	Ping(ctx context.Context) error
}

type healthComponent struct {
	Status    string `json:"status"`
	LatencyMS int64  `json:"latency_ms"`
	Critical  bool   `json:"critical"`
}

type healthReport struct {
	Service    string                     `json:"service"`
	Status     string                     `json:"status"`
	CheckedAt  string                     `json:"checked_at"`
	Components map[string]healthComponent `json:"components"`
}

type healthCheck struct {
	name     string
	critical bool
	pinger   Pinger
}

// healthDetailsHandler atiende GET /health/details: comprueba en paralelo la base (critica) y
// Docker (no critica: el monitor sigue en pie sin el). No expone hosts, rutas ni errores
// internos; /health sigue siendo el liveness y solo depende de la base.
func healthDetailsHandler(checks []healthCheck, now func() time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		results := make([]healthComponent, len(checks))

		var wg sync.WaitGroup

		for i, check := range checks {
			wg.Add(1)

			go func() {
				defer wg.Done()

				results[i] = runHealthCheck(r.Context(), check)
			}()
		}

		wg.Wait()

		report := healthReport{
			Service:    "monitoreo",
			Status:     "ok",
			CheckedAt:  now().UTC().Format(time.RFC3339),
			Components: make(map[string]healthComponent, len(checks)),
		}
		code := http.StatusOK

		for i, check := range checks {
			report.Components[check.name] = results[i]

			if results[i].Status == "ok" {
				continue
			}

			if check.critical {
				report.Status = "down"
				code = http.StatusServiceUnavailable
			} else if report.Status == "ok" {
				report.Status = "degraded"
			}
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(report)
	}
}

func runHealthCheck(parent context.Context, check healthCheck) healthComponent {
	ctx, cancel := context.WithTimeout(parent, healthCheckTimeout)
	defer cancel()

	start := time.Now()
	status := "ok"

	if check.pinger == nil || check.pinger.Ping(ctx) != nil {
		status = "down"
	}

	return healthComponent{Status: status, LatencyMS: time.Since(start).Milliseconds(), Critical: check.critical}
}
