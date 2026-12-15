package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakePinger struct {
	err   error
	block bool
}

func (f fakePinger) Ping(ctx context.Context) error {
	if f.block {
		<-ctx.Done()

		return ctx.Err()
	}

	return f.err
}

func callHealth(t *testing.T, db, dk Pinger) (int, healthReport, string) {
	t.Helper()

	handler := healthDetailsHandler([]healthCheck{
		{name: "database", critical: true, pinger: db},
		{name: "docker", critical: false, pinger: dk},
	}, func() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) })

	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodGet, "/health/details", nil))

	var report healthReport
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatalf("respuesta no es JSON: %v", err)
	}

	return rec.Code, report, rec.Body.String()
}

func TestHealthDetailsOK(t *testing.T) {
	code, report, _ := callHealth(t, fakePinger{}, fakePinger{})

	if code != 200 || report.Status != "ok" || report.Service != "monitoreo" || report.CheckedAt != "2026-12-01T10:00:00Z" {
		t.Fatalf("code=%d report=%+v", code, report)
	}

	if !report.Components["database"].Critical || report.Components["docker"].Critical {
		t.Fatalf("criticidad incorrecta: %+v", report.Components)
	}
}

func TestHealthDetailsDockerDownIsDegraded(t *testing.T) {
	code, report, body := callHealth(t, fakePinger{}, fakePinger{err: errors.New("dial tcp turismoapp-docker-proxy:2375: refused")})

	if code != 200 || report.Status != "degraded" || report.Components["docker"].Status != "down" || report.Components["database"].Status != "ok" {
		t.Fatalf("code=%d report=%+v", code, report)
	}

	if strings.Contains(body, "docker-proxy") || strings.Contains(body, "refused") {
		t.Fatalf("la respuesta filtra detalles internos: %s", body)
	}
}

func TestHealthDetailsDatabaseDownIs503(t *testing.T) {
	code, report, _ := callHealth(t, fakePinger{err: errors.New("boom")}, fakePinger{})

	if code != 503 || report.Status != "down" || report.Components["database"].Status != "down" {
		t.Fatalf("code=%d report=%+v", code, report)
	}
}

func TestHealthDetailsNilDockerAndTimeout(t *testing.T) {
	code, report, _ := callHealth(t, fakePinger{}, nil)
	if code != 200 || report.Status != "degraded" {
		t.Fatalf("docker nulo: code=%d report=%+v", code, report)
	}

	start := time.Now()
	code, report, _ = callHealth(t, fakePinger{block: true}, fakePinger{block: true})

	if code != 503 || report.Status != "down" {
		t.Fatalf("timeout: code=%d report=%+v", code, report)
	}

	// En paralelo: ambas esperan 2 s a la vez, no 4.
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("las comprobaciones no corren en paralelo: %s", elapsed)
	}
}
