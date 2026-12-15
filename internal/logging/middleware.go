package logging

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// HeaderRequestID es la cabecera con el identificador de la peticion.
const HeaderRequestID = "X-Request-Id"

// Middleware asigna un identificador a cada peticion y escribe una linea de acceso al
// terminar (metodo, ruta, estado y duracion). Respeta el identificador que llega de otro
// servicio o del proxy si es valido; si no, genera uno. Lo devuelve en la respuesta para
// que se pueda citar al reportar un problema. /health y /health/details no se registran.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(HeaderRequestID)
		if !validRequestID(id) {
			id = uuid.NewString()
		}

		w.Header().Set(HeaderRequestID, id)

		ctx := WithRequestID(r.Context(), id)
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()

		next.ServeHTTP(recorder, r.WithContext(ctx))

		if r.URL.Path == "/health" || r.URL.Path == "/health/details" {
			return
		}

		slog.LogAttrs(ctx, slog.LevelInfo, "http request",
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", recorder.status),
			slog.Int64("duration_ms", time.Since(start).Milliseconds()),
		)
	})
}

// validRequestID acepta hasta 64 letras, digitos, guiones y guiones bajos: nada que pueda
// romper una linea de registro o una cabecera.
func validRequestID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}

	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}

	return true
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *statusRecorder) WriteHeader(status int) {
	if !r.wroteHeader {
		r.status = status
		r.wroteHeader = true
	}

	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.wroteHeader = true

	return r.ResponseWriter.Write(b)
}

// Flush permite respuestas por partes (descargas, proxies).
func (r *statusRecorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Unwrap deja que http.ResponseController llegue al ResponseWriter original.
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}
