// Package logging deja los registros del servicio en JSON (una linea por evento, con
// nivel, mensaje y atributos) y agrega a cada linea el identificador de la peticion que
// la produjo y, si la hizo un usuario autenticado, su identificador (COM-RNF-OBS-02,
// DEF-044-06-09). El monitoreo lee el campo "level".
package logging

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
)

type (
	requestIDKey struct{}
	userIDKey    struct{}
)

// WithRequestID guarda el identificador de la peticion en el contexto.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestID devuelve el identificador de la peticion, o "" si no hay.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)

	return id
}

// WithUserID guarda en el contexto el usuario autenticado de la peticion, para que sus
// registros digan quien la hizo (lo pone el middleware de autenticacion).
func WithUserID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, userIDKey{}, id)
}

// Setup instala como predeterminado un manejador JSON sobre la salida de errores, con el
// nivel de LOG_LEVEL (debug, info, warn o error; info si no se indica). Tambien redirige
// el paquete log, que pasa a escribir en JSON con nivel info.
func Setup() {
	slog.SetDefault(New(os.Stderr, ParseLevel(os.Getenv("LOG_LEVEL"))))
}

// New crea el registrador JSON con el identificador de peticion.
func New(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(contextHandler{
		Handler: slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level}),
	})
}

// ParseLevel interpreta LOG_LEVEL; un valor desconocido o vacio es info.
func ParseLevel(value string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func hasAttr(record slog.Record, key string) bool {
	found := false

	record.Attrs(func(attr slog.Attr) bool {
		found = attr.Key == key

		return !found
	})

	return found
}

// contextHandler agrega request_id (y user_id) a cada registro hecho con un contexto de
// peticion (slog.InfoContext, slog.WarnContext...).
type contextHandler struct {
	slog.Handler
}

func (h contextHandler) Handle(ctx context.Context, record slog.Record) error {
	if id := RequestID(ctx); id != "" {
		record.AddAttrs(slog.String("request_id", id))
	}

	if id, _ := ctx.Value(userIDKey{}).(string); id != "" && !hasAttr(record, "user_id") {
		record.AddAttrs(slog.String("user_id", id))
	}

	return h.Handler.Handle(ctx, record)
}

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return contextHandler{Handler: h.Handler.WithAttrs(attrs)}
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	return contextHandler{Handler: h.Handler.WithGroup(name)}
}
