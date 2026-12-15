// Package httptransport (monitor) expone el monitoreo del sistema al panel de
// administracion. Las peticiones llegan a traves del servicio de contenido, que las
// reenvia sin cambiarlas; aqui se vuelve a verificar el token.
package httptransport

import (
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/AlexCream/go-monitoring-service/internal/apperr"
	"github.com/AlexCream/go-monitoring-service/internal/httpx"
	"github.com/AlexCream/go-monitoring-service/internal/monitor/application"
	"github.com/google/uuid"
)

// Base es el prefijo de todos los endpoints de monitoreo.
const Base = "/api/v1/manage/system"

// Handler atiende los endpoints de monitoreo.
type Handler struct {
	service *application.Service
}

// NewHandler crea el handler.
func NewHandler(service *application.Service) *Handler {
	return &Handler{service: service}
}

// RegisterRoutes registra los endpoints. requireAdmin debe incluir la autenticacion y el
// rol ADMINISTRATOR.
func (h *Handler) RegisterRoutes(mux *http.ServeMux, requireAdmin func(http.Handler) http.Handler) {
	route := func(pattern string, handler http.HandlerFunc) {
		mux.Handle("GET "+Base+pattern, requireAdmin(noStore(handler)))
	}

	route("/overview", h.overview)
	route("/containers/{name}/metrics", h.containerMetrics)
	route("/database", h.database)
	route("/cache", h.cache)
	route("/logs", h.logs)
	route("/logs/files", h.logFiles)
	route("/logs/files/{id}/download", h.downloadLogFile)
}

// noStore: el estado del sistema no se guarda en caches.
func noStore(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		next(w, r)
	})
}

func respond(w http.ResponseWriter, r *http.Request, value any, err error) {
	if err != nil {
		httpx.HandleError(w, r, err)

		return
	}

	httpx.WriteJSON(w, http.StatusOK, value)
}

func (h *Handler) overview(w http.ResponseWriter, r *http.Request) {
	overview, err := h.service.Overview(r.Context())
	respond(w, r, overview, err)
}

func (h *Handler) containerMetrics(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()

	from, to, err := h.service.MetricsRange(query.Get("from"), query.Get("to"))
	if err != nil {
		httpx.HandleError(w, r, err)

		return
	}

	series, err := h.service.ContainerSeries(r.Context(), r.PathValue("name"), from, to, query.Get("step"))
	respond(w, r, series, err)
}

func (h *Handler) database(w http.ResponseWriter, r *http.Request) {
	stats, err := h.service.Database(r.Context())
	respond(w, r, stats, err)
}

func (h *Handler) cache(w http.ResponseWriter, r *http.Request) {
	stats, err := h.service.Cache(r.Context())
	respond(w, r, stats, err)
}

// queryInt lee un parametro entero de la consulta. Ausente, cero o negativo da 0 (el servicio
// lo trata como "sin valor": limit vuelve a su valor por defecto y before_id se ignora);
// solo un valor no numerico es un error 400.
func queryInt(r *http.Request, name string) (int64, error) {
	value := r.URL.Query().Get(name)
	if value == "" {
		return 0, nil
	}

	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, apperr.Invalid("invalid_"+name, name+" must be an integer")
	}

	return max(number, 0), nil
}

func (h *Handler) logs(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()

	from, to, err := h.service.LogsRange(query.Get("from"), query.Get("to"))
	if err != nil {
		httpx.HandleError(w, r, err)

		return
	}

	limit, err := queryInt(r, "limit")
	if err != nil {
		httpx.HandleError(w, r, err)

		return
	}

	beforeID, err := queryInt(r, "before_id")
	if err != nil {
		httpx.HandleError(w, r, err)

		return
	}

	page, err := h.service.Logs(r.Context(), application.LogQuery{
		Containers: query.Get("container"),
		Levels:     query.Get("level"),
		Stream:     query.Get("stream"),
		Query:      query.Get("q"),
		From:       from,
		To:         to,
		BeforeID:   beforeID,
		Limit:      int(limit),
	})
	respond(w, r, page, err)
}

func (h *Handler) logFiles(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()

	req, err := httpx.PageRequest(r)
	if err != nil {
		httpx.HandleError(w, r, err)

		return
	}

	filter := application.FileFilter{Container: query.Get("container")}

	if filter.From, filter.To, err = application.OptionalRange(query.Get("from"), query.Get("to")); err != nil {
		httpx.HandleError(w, r, err)

		return
	}

	files, err := h.service.LogFiles(r.Context(), filter, req)
	respond(w, r, files, err)
}

func (h *Handler) downloadLogFile(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpx.HandleError(w, r, apperr.Invalid("invalid_id", "Invalid id"))

		return
	}

	file, body, err := h.service.OpenLogFile(r.Context(), id)
	if err != nil {
		httpx.HandleError(w, r, err)

		return
	}

	defer body.Close()

	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+file.FileName()+`"`)
	w.Header().Set("Content-Length", strconv.FormatInt(file.SizeBytes, 10))
	w.WriteHeader(http.StatusOK)

	if _, err := io.Copy(w, body); err != nil {
		slog.WarnContext(r.Context(), "download log file", "id", id, "error", err)
	}
}
