// Package httpx reune las utilidades HTTP comunes de la capa de transporte: respuestas
// JSON, traduccion de errores de aplicacion, lectura del cuerpo y parametros.
package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/AlexCream/go-monitoring-service/internal/apperr"
	"github.com/AlexCream/go-monitoring-service/internal/page"
	"github.com/google/uuid"
)

// MaxJSONBody es el tamano maximo del cuerpo JSON de una peticion.
const MaxJSONBody = 1 << 20

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// WriteJSON responde con el estado y el valor serializado.
func WriteJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	if value == nil {
		return
	}

	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Error("write response", "error", err)
	}
}

// WriteError responde con el formato comun de errores.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	WriteJSON(w, status, errorBody{Error: errorDetail{Code: code, Message: message}})
}

// NoContent responde 204.
func NoContent(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNoContent)
}

// HandleError traduce un error de la aplicacion. Los que no son *apperr.Error son
// fallos internos: se registran y se responde un 500 generico sin detalles.
func HandleError(w http.ResponseWriter, r *http.Request, err error) {
	appErr, ok := apperr.As(err)
	if !ok {
		if isBodyTooLarge(err) {
			WriteError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "Request body is too large")

			return
		}

		slog.ErrorContext(r.Context(), "internal error", "method", r.Method, "path", r.URL.Path, "error", err)
		WriteError(w, http.StatusInternalServerError, "internal_error", "Internal server error")

		return
	}

	WriteError(w, statusOf(appErr.Kind), appErr.Code, appErr.Message)
}

func statusOf(kind apperr.Kind) int {
	switch kind {
	case apperr.KindInvalid:
		return http.StatusBadRequest
	case apperr.KindUnauthorized:
		return http.StatusUnauthorized
	case apperr.KindForbidden:
		return http.StatusForbidden
	case apperr.KindNotFound:
		return http.StatusNotFound
	case apperr.KindConflict:
		return http.StatusConflict
	case apperr.KindTooLarge:
		return http.StatusRequestEntityTooLarge
	case apperr.KindUnsupported:
		return http.StatusUnsupportedMediaType
	case apperr.KindUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func isBodyTooLarge(err error) bool {
	var maxBytes *http.MaxBytesError

	return errors.As(err, &maxBytes)
}

// DecodeJSON lee un unico objeto JSON del cuerpo y rechaza campos desconocidos
// (COM-RNF-SEG-08).
func DecodeJSON(w http.ResponseWriter, r *http.Request, destination any) error {
	r.Body = http.MaxBytesReader(w, r.Body, MaxJSONBody)

	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(destination); err != nil {
		if isBodyTooLarge(err) {
			return err
		}

		return apperr.Invalid("invalid_request", "Invalid request body")
	}

	// No se admite contenido extra despues del objeto.
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return apperr.Invalid("invalid_request", "Invalid request body")
	}

	return nil
}

// PathUUID lee un parametro de ruta como UUID.
func PathUUID(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		return uuid.Nil, apperr.Invalid("invalid_id", "Invalid "+name)
	}

	return id, nil
}

// PageRequest lee limit y offset de la consulta; los valores fuera de rango se ajustan.
func PageRequest(r *http.Request) (page.Request, error) {
	var req page.Request

	query := r.URL.Query()

	if value := query.Get("limit"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil {
			return req, apperr.Invalid("invalid_limit", "limit must be an integer")
		}

		req.Limit = limit
	}

	if value := query.Get("offset"); value != "" {
		offset, err := strconv.Atoi(value)
		if err != nil {
			return req, apperr.Invalid("invalid_offset", "offset must be an integer")
		}

		req.Offset = offset
	}

	return req.Normalize(), nil
}

// QueryUUIDs lee un parametro con uno o varios UUID separados por coma.
func QueryUUIDs(r *http.Request, name string) ([]uuid.UUID, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return nil, nil
	}

	parts := strings.Split(raw, ",")
	ids := make([]uuid.UUID, 0, len(parts))

	for _, part := range parts {
		id, err := uuid.Parse(strings.TrimSpace(part))
		if err != nil {
			return nil, apperr.Invalid("invalid_"+name, name+" must be a UUID list")
		}

		ids = append(ids, id)
	}

	return ids, nil
}

// QueryUUID lee un parametro opcional UUID.
func QueryUUID(r *http.Request, name string) (*uuid.UUID, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return nil, nil
	}

	id, err := uuid.Parse(raw)
	if err != nil {
		return nil, apperr.Invalid("invalid_"+name, name+" must be a UUID")
	}

	return &id, nil
}
