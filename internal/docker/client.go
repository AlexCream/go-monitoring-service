// Package docker lee el estado, el consumo y los registros de los contenedores a traves de
// la API de Docker Engine. Solo hace peticiones GET: en el despliegue habla con un proxy
// del socket de Docker que no permite nada mas (docker-socket-proxy).
package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ProjectLabel es la etiqueta con que docker compose marca el proyecto de un contenedor.
const (
	ProjectLabel = "com.docker.compose.project"
	ServiceLabel = "com.docker.compose.service"
)

// Client es un cliente minimo de la API de Docker Engine.
type Client struct {
	base    string
	project string
	http    *http.Client
}

// New crea el cliente. host es la direccion de la API (tcp://docker-proxy:2375 o
// http://...); project limita las consultas a los contenedores de ese proyecto de compose.
func New(host, project string) (*Client, error) {
	host = strings.TrimRight(host, "/")

	switch {
	case strings.HasPrefix(host, "tcp://"):
		host = "http://" + strings.TrimPrefix(host, "tcp://")
	case strings.HasPrefix(host, "http://"), strings.HasPrefix(host, "https://"):
	default:
		return nil, fmt.Errorf("docker host must be tcp://, http:// or https://, got %q", host)
	}

	if project == "" {
		return nil, errors.New("docker compose project is required")
	}

	return &Client{
		base:    host,
		project: project,
		// Las estadisticas tardan alrededor de un segundo: Docker mide dos lecturas.
		http: &http.Client{Timeout: 30 * time.Second},
	}, nil
}

// Container es un contenedor del proyecto.
type Container struct {
	ID string
	// Service es el nombre del servicio en compose (postgres, content...): identifica al
	// contenedor aunque se recree.
	Service string
	Name    string
	Image   string
	State   string
	Status  string
}

// Details es el estado detallado de un contenedor.
type Details struct {
	Running      bool
	Status       string
	Health       string
	StartedAt    *time.Time
	RestartCount int
	TTY          bool
}

// Info describe la maquina anfitriona.
type Info struct {
	CPUs            int
	MemoryBytes     int64
	ServerVersion   string
	OperatingSystem string
	KernelVersion   string
}

// Usage es el consumo de un contenedor en un instante. Los contadores de red y disco son
// acumulados desde que arranco el contenedor.
type Usage struct {
	Read        time.Time
	CPUPercent  float64
	MemoryBytes int64
	MemoryLimit int64
	PIDs        int
	NetRx       int64
	NetTx       int64
	BlockRead   int64
	BlockWrite  int64
}

// LogEntry es una linea de log de un contenedor.
type LogEntry struct {
	Time    time.Time
	Stream  string
	Message string
}

// ErrNotFound indica que el contenedor ya no existe.
var ErrNotFound = errors.New("container not found")

func (c *Client) get(ctx context.Context, path string, query url.Values) (*http.Response, error) {
	target := c.base + path

	if len(query) > 0 {
		target += "?" + query.Encode()
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}

	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("docker %s: %w", path, err)
	}

	if response.StatusCode == http.StatusNotFound {
		response.Body.Close()

		return nil, ErrNotFound
	}

	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 512))
		response.Body.Close()

		return nil, fmt.Errorf("docker %s: status %d: %s", path, response.StatusCode, strings.TrimSpace(string(body)))
	}

	return response, nil
}

func (c *Client) getJSON(ctx context.Context, path string, query url.Values, destination any) error {
	response, err := c.get(ctx, path, query)
	if err != nil {
		return err
	}

	defer response.Body.Close()

	if err := json.NewDecoder(response.Body).Decode(destination); err != nil {
		return fmt.Errorf("decode docker %s: %w", path, err)
	}

	return nil
}

// Ping comprueba que la API responde.
func (c *Client) Ping(ctx context.Context) error {
	response, err := c.get(ctx, "/_ping", nil)
	if err != nil {
		return err
	}

	response.Body.Close()

	return nil
}

// Containers lista los contenedores del proyecto, tambien los detenidos.
func (c *Client) Containers(ctx context.Context) ([]Container, error) {
	filters, _ := json.Marshal(map[string][]string{"label": {ProjectLabel + "=" + c.project}})

	var raw []struct {
		ID     string            `json:"Id"`
		Names  []string          `json:"Names"`
		Image  string            `json:"Image"`
		State  string            `json:"State"`
		Status string            `json:"Status"`
		Labels map[string]string `json:"Labels"`
	}

	if err := c.getJSON(ctx, "/containers/json", url.Values{"all": {"true"}, "filters": {string(filters)}}, &raw); err != nil {
		return nil, err
	}

	containers := make([]Container, 0, len(raw))

	for _, item := range raw {
		// La API filtra por la etiqueta, pero se comprueba de nuevo: el proxy podria
		// ignorar el filtro y los contenedores de otros proyectos no se deben leer.
		if item.Labels[ProjectLabel] != c.project {
			continue
		}

		container := Container{
			ID:      item.ID,
			Service: item.Labels[ServiceLabel],
			Image:   item.Image,
			State:   item.State,
			Status:  item.Status,
		}

		if len(item.Names) > 0 {
			container.Name = strings.TrimPrefix(item.Names[0], "/")
		}

		if container.Service == "" {
			container.Service = container.Name
		}

		containers = append(containers, container)
	}

	return containers, nil
}

// Inspect devuelve el estado detallado de un contenedor.
func (c *Client) Inspect(ctx context.Context, id string) (*Details, error) {
	var raw struct {
		RestartCount int `json:"RestartCount"`
		State        struct {
			Status    string `json:"Status"`
			Running   bool   `json:"Running"`
			StartedAt string `json:"StartedAt"`
			Health    *struct {
				Status string `json:"Status"`
			} `json:"Health"`
		} `json:"State"`
		Config struct {
			TTY bool `json:"Tty"`
		} `json:"Config"`
	}

	if err := c.getJSON(ctx, "/containers/"+url.PathEscape(id)+"/json", nil, &raw); err != nil {
		return nil, err
	}

	details := &Details{
		Running:      raw.State.Running,
		Status:       raw.State.Status,
		RestartCount: raw.RestartCount,
		TTY:          raw.Config.TTY,
	}

	if raw.State.Health != nil {
		details.Health = raw.State.Health.Status
	}

	// Docker usa 0001-01-01 para un contenedor que nunca arranco.
	if started, err := time.Parse(time.RFC3339Nano, raw.State.StartedAt); err == nil && started.Year() > 1 {
		details.StartedAt = &started
	}

	return details, nil
}

// Info devuelve los datos de la maquina anfitriona.
func (c *Client) Info(ctx context.Context) (*Info, error) {
	var raw struct {
		NCPU            int    `json:"NCPU"`
		MemTotal        int64  `json:"MemTotal"`
		ServerVersion   string `json:"ServerVersion"`
		OperatingSystem string `json:"OperatingSystem"`
		KernelVersion   string `json:"KernelVersion"`
	}

	if err := c.getJSON(ctx, "/info", nil, &raw); err != nil {
		return nil, err
	}

	return &Info{
		CPUs:            raw.NCPU,
		MemoryBytes:     raw.MemTotal,
		ServerVersion:   raw.ServerVersion,
		OperatingSystem: raw.OperatingSystem,
		KernelVersion:   raw.KernelVersion,
	}, nil
}

// statsResponse es la parte que se usa de GET /containers/{id}/stats.
type statsResponse struct {
	Read     time.Time `json:"read"`
	CPUStats cpuStats  `json:"cpu_stats"`
	PreCPU   cpuStats  `json:"precpu_stats"`
	Memory   struct {
		Usage int64            `json:"usage"`
		Limit int64            `json:"limit"`
		Stats map[string]int64 `json:"stats"`
	} `json:"memory_stats"`
	PIDs struct {
		Current int `json:"current"`
	} `json:"pids_stats"`
	Networks map[string]struct {
		RxBytes int64 `json:"rx_bytes"`
		TxBytes int64 `json:"tx_bytes"`
	} `json:"networks"`
	Blkio struct {
		IOServiceBytes []struct {
			Op    string `json:"op"`
			Value int64  `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
}

type cpuStats struct {
	Usage struct {
		Total  uint64   `json:"total_usage"`
		PerCPU []uint64 `json:"percpu_usage"`
	} `json:"cpu_usage"`
	System     uint64 `json:"system_cpu_usage"`
	OnlineCPUs int    `json:"online_cpus"`
}

// Stats devuelve el consumo actual de un contenedor en marcha.
func (c *Client) Stats(ctx context.Context, id string) (*Usage, error) {
	var raw statsResponse

	if err := c.getJSON(ctx, "/containers/"+url.PathEscape(id)+"/stats", url.Values{"stream": {"false"}}, &raw); err != nil {
		return nil, err
	}

	return raw.usage(), nil
}

// usage calcula el consumo como lo muestra "docker stats".
func (s statsResponse) usage() *Usage {
	usage := &Usage{Read: s.Read, MemoryLimit: s.Memory.Limit, PIDs: s.PIDs.Current}

	cpuDelta := float64(s.CPUStats.Usage.Total) - float64(s.PreCPU.Usage.Total)
	systemDelta := float64(s.CPUStats.System) - float64(s.PreCPU.System)

	cpus := s.CPUStats.OnlineCPUs
	if cpus == 0 {
		cpus = len(s.CPUStats.Usage.PerCPU)
	}

	if cpuDelta > 0 && systemDelta > 0 && cpus > 0 {
		usage.CPUPercent = cpuDelta / systemDelta * float64(cpus) * 100
	}

	// La memoria en uso excluye la cache de archivos que el sistema puede liberar
	// (inactive_file en cgroup v2, total_inactive_file en v1).
	usage.MemoryBytes = s.Memory.Usage

	inactive, ok := s.Memory.Stats["inactive_file"]
	if !ok {
		inactive = s.Memory.Stats["total_inactive_file"]
	}

	if inactive > 0 && inactive < usage.MemoryBytes {
		usage.MemoryBytes -= inactive
	}

	for _, network := range s.Networks {
		usage.NetRx += network.RxBytes
		usage.NetTx += network.TxBytes
	}

	for _, entry := range s.Blkio.IOServiceBytes {
		switch strings.ToLower(entry.Op) {
		case "read":
			usage.BlockRead += entry.Value
		case "write":
			usage.BlockWrite += entry.Value
		}
	}

	return usage
}

// Logs devuelve hasta max lineas escritas despues de since, de la mas antigua a la mas
// reciente. tty indica que el contenedor usa terminal (su salida no viene multiplexada).
func (c *Client) Logs(ctx context.Context, id string, since time.Time, max int, tty bool) ([]LogEntry, error) {
	query := url.Values{
		"stdout":     {"true"},
		"stderr":     {"true"},
		"timestamps": {"true"},
	}

	if !since.IsZero() {
		query.Set("since", strconv.FormatInt(since.Unix(), 10)+"."+fmt.Sprintf("%09d", since.Nanosecond()))
	}

	response, err := c.get(ctx, "/containers/"+url.PathEscape(id)+"/logs", query)
	if err != nil {
		return nil, err
	}

	defer response.Body.Close()

	return readLogs(response.Body, max, tty)
}

// maxLineBytes acota una linea de log; lo que sobra se descarta.
const maxLineBytes = 16 << 10

// readLogs separa el flujo de logs en lineas. Sin terminal, Docker antepone a cada trozo
// una cabecera de 8 bytes: el flujo (1 stdout, 2 stderr), tres ceros y el tamano.
func readLogs(body io.Reader, max int, tty bool) ([]LogEntry, error) {
	var entries []LogEntry

	add := func(stream string, line []byte) bool {
		if entry, ok := parseLine(stream, line); ok {
			entries = append(entries, entry)
		}

		return max <= 0 || len(entries) < max
	}

	if tty {
		scanner := bufio.NewScanner(body)
		scanner.Buffer(make([]byte, 64<<10), 1<<20)

		for scanner.Scan() {
			if !add("stdout", scanner.Bytes()) {
				break
			}
		}

		return entries, scanner.Err()
	}

	reader := bufio.NewReader(body)
	header := make([]byte, 8)

	// Una linea puede repartirse en varios trozos: se acumula por flujo hasta el salto.
	pending := map[string][]byte{}

	for {
		if _, err := io.ReadFull(reader, header); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}

			return entries, err
		}

		stream := "stdout"
		if header[0] == 2 {
			stream = "stderr"
		}

		size := binary.BigEndian.Uint32(header[4:])

		chunk := make([]byte, size)
		if _, err := io.ReadFull(reader, chunk); err != nil {
			return entries, err
		}

		buffer := append(pending[stream], chunk...)

		for {
			index := bytes.IndexByte(buffer, '\n')
			if index < 0 {
				break
			}

			if !add(stream, buffer[:index]) {
				return entries, nil
			}

			buffer = buffer[index+1:]
		}

		pending[stream] = buffer
	}

	for _, stream := range []string{"stdout", "stderr"} {
		if rest := pending[stream]; len(rest) > 0 && (max <= 0 || len(entries) < max) {
			add(stream, rest)
		}
	}

	// stdout y stderr llegan intercalados por trozos: se ordenan por su marca de tiempo.
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Time.Before(entries[j].Time) })

	return entries, nil
}

// parseLine separa la marca de tiempo (RFC 3339 con nanosegundos) del mensaje.
func parseLine(stream string, line []byte) (LogEntry, bool) {
	text := strings.TrimRight(string(line), "\r")

	stamp, message, found := strings.Cut(text, " ")
	if !found {
		stamp, message = text, ""
	}

	logged, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return LogEntry{}, false
	}

	if len(message) > maxLineBytes {
		message = message[:maxLineBytes]
	}

	return LogEntry{Time: logged, Stream: stream, Message: strings.ToValidUTF8(message, "�")}, true
}
