package docker

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// frame arma un trozo del flujo multiplexado de Docker.
func frame(stream byte, payload string) []byte {
	header := make([]byte, 8)
	header[0] = stream
	binary.BigEndian.PutUint32(header[4:], uint32(len(payload)))

	return append(header, payload...)
}

func TestReadLogsDemultiplexes(t *testing.T) {
	var body bytes.Buffer

	body.Write(frame(1, "2026-11-03T10:00:00.000000001Z INFO arranco\n2026-11-03T10:00:01Z otra "))
	// La linea de stdout se completa en el siguiente trozo; entre medias llega stderr.
	body.Write(frame(2, "2026-11-03T10:00:00.5Z ERROR fallo\n"))
	body.Write(frame(1, "parte\n"))
	body.Write(frame(1, "sin-marca-de-tiempo\n"))

	entries, err := readLogs(&body, 0, false)
	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 3 {
		t.Fatalf("entries: %+v", entries)
	}

	want := []struct{ stream, message string }{
		{"stdout", "INFO arranco"},
		{"stderr", "ERROR fallo"},
		{"stdout", "otra parte"},
	}

	for i, w := range want {
		if entries[i].Stream != w.stream || entries[i].Message != w.message {
			t.Errorf("entry %d: %+v, want %+v", i, entries[i], w)
		}
	}

	if entries[0].Time.Nanosecond() != 1 {
		t.Errorf("nanoseconds lost: %v", entries[0].Time)
	}
}

func TestReadLogsStopsAtMaxAndReadsTTY(t *testing.T) {
	var body bytes.Buffer

	for i := range 5 {
		body.Write(frame(1, "2026-11-03T10:00:0"+string(rune('0'+i))+"Z linea\n"))
	}

	entries, err := readLogs(&body, 2, false)
	if err != nil || len(entries) != 2 {
		t.Fatalf("max: %d %v", len(entries), err)
	}

	tty := strings.NewReader("2026-11-03T10:00:00Z hola\r\n2026-11-03T10:00:01Z adios\n")

	entries, err = readLogs(tty, 0, true)
	if err != nil || len(entries) != 2 || entries[0].Message != "hola" || entries[1].Stream != "stdout" {
		t.Fatalf("tty: %+v %v", entries, err)
	}
}

func TestUsageMatchesDockerStats(t *testing.T) {
	var raw statsResponse

	err := json.Unmarshal([]byte(`{
		"read": "2026-11-03T10:00:00Z",
		"cpu_stats": {"cpu_usage": {"total_usage": 3000}, "system_cpu_usage": 20000, "online_cpus": 4},
		"precpu_stats": {"cpu_usage": {"total_usage": 1000}, "system_cpu_usage": 10000},
		"memory_stats": {"usage": 1000, "limit": 4000, "stats": {"inactive_file": 200}},
		"pids_stats": {"current": 7},
		"networks": {"eth0": {"rx_bytes": 10, "tx_bytes": 20}, "eth1": {"rx_bytes": 1, "tx_bytes": 2}},
		"blkio_stats": {"io_service_bytes_recursive": [
			{"op": "read", "value": 5}, {"op": "Write", "value": 6}, {"op": "Read", "value": 1}]}
	}`), &raw)
	if err != nil {
		t.Fatal(err)
	}

	usage := raw.usage()

	// (3000-1000)/(20000-10000) * 4 CPU * 100 = 80 %.
	if usage.CPUPercent != 80 {
		t.Errorf("cpu: %v", usage.CPUPercent)
	}

	if usage.MemoryBytes != 800 || usage.MemoryLimit != 4000 || usage.PIDs != 7 {
		t.Errorf("memory: %+v", usage)
	}

	if usage.NetRx != 11 || usage.NetTx != 22 || usage.BlockRead != 6 || usage.BlockWrite != 6 {
		t.Errorf("io: %+v", usage)
	}
}

func TestClientOnlyReturnsProjectContainers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/containers/json":
			if !strings.Contains(r.URL.Query().Get("filters"), ProjectLabel+"=turismoapp-infra") {
				t.Errorf("missing project filter: %s", r.URL.RawQuery)
			}

			_, _ = w.Write([]byte(`[
				{"Id": "aaa", "Names": ["/turismoapp-content"], "Image": "content", "State": "running",
				 "Labels": {"com.docker.compose.project": "turismoapp-infra", "com.docker.compose.service": "content"}},
				{"Id": "bbb", "Names": ["/vikunja"], "State": "running",
				 "Labels": {"com.docker.compose.project": "vikunja"}}]`))
		case "/containers/aaa/json":
			_, _ = w.Write([]byte(`{"RestartCount": 2, "State": {"Status": "running", "Running": true,
				"StartedAt": "2026-11-03T09:00:00Z", "Health": {"Status": "healthy"}}, "Config": {"Tty": false}}`))
		case "/containers/zzz/json":
			http.NotFound(w, r)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := New(strings.Replace(server.URL, "http://", "tcp://", 1), "turismoapp-infra")
	if err != nil {
		t.Fatal(err)
	}

	containers, err := client.Containers(context.Background())
	if err != nil || len(containers) != 1 || containers[0].Service != "content" || containers[0].Name != "turismoapp-content" {
		t.Fatalf("containers: %+v %v", containers, err)
	}

	details, err := client.Inspect(context.Background(), "aaa")
	if err != nil || details.Health != "healthy" || details.RestartCount != 2 || details.StartedAt == nil ||
		!details.StartedAt.Equal(time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("inspect: %+v %v", details, err)
	}

	if _, err := client.Inspect(context.Background(), "zzz"); err != ErrNotFound {
		t.Errorf("missing container: %v", err)
	}

	if _, err := New("unix:///var/run/docker.sock", "x"); err == nil {
		t.Error("unix sockets are not supported: the monitor talks to the proxy over TCP")
	}
}
