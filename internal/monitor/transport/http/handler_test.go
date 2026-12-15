package httptransport

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/AlexCream/go-monitoring-service/internal/apperr"
)

func TestQueryIntAcotaNegativos(t *testing.T) {
	casos := map[string]int64{
		"":     0, // ausente
		"0":    0,
		"-1":   0, // negativo: igual que 0, no es error
		"-999": 0,
		"7":    7,
		"500":  500,
	}

	for valor, esperado := range casos {
		req := httptest.NewRequest("GET", "/logs?limit="+valor, nil)

		got, err := queryInt(req, "limit")
		if err != nil {
			t.Fatalf("limit=%q: error inesperado: %v", valor, err)
		}

		if got != esperado {
			t.Errorf("limit=%q: obtuvo %d, esperaba %d", valor, got, esperado)
		}
	}
}

func TestQueryIntNoNumericoEs400(t *testing.T) {
	for _, nombre := range []string{"limit", "before_id"} {
		for _, valor := range []string{"abc", "1.5", "9999999999999999999"} {
			req := httptest.NewRequest("GET", "/logs?"+nombre+"="+valor, nil)

			_, err := queryInt(req, nombre)
			if err == nil {
				t.Fatalf("%s=%q: esperaba error", nombre, valor)
			}

			var appErr *apperr.Error
			if !errors.As(err, &appErr) || appErr.Code != "invalid_"+nombre || appErr.Kind != apperr.KindInvalid {
				t.Errorf("%s=%q: error %v, esperaba invalid_%s (400)", nombre, valor, err, nombre)
			}
		}
	}
}
