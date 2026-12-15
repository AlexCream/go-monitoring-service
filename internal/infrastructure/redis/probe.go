// Package redis lee el estado de Redis (la cache y el limite de peticiones de los
// servicios) con el comando INFO. No lee claves ni valores.
package redis

import (
	"bufio"
	"context"
	"strconv"
	"strings"

	"github.com/AlexCream/go-monitoring-service/internal/monitor/application"
	goredis "github.com/redis/go-redis/v9"
)

// Probe implementa la sonda de Redis.
type Probe struct {
	client *goredis.Client
}

var _ application.Probe[application.CacheStats] = (*Probe)(nil)

// NewProbe crea la sonda.
func NewProbe(client *goredis.Client) *Probe {
	return &Probe{client: client}
}

// Stats devuelve la memoria, los clientes y la eficacia de la cache.
func (p *Probe) Stats(ctx context.Context) (*application.CacheStats, error) {
	raw, err := p.client.Info(ctx, "server", "clients", "memory", "stats", "keyspace").Result()
	if err != nil {
		return nil, err
	}

	return parseInfo(raw), nil
}

// parseInfo interpreta la salida de INFO: lineas "clave:valor" agrupadas en secciones.
func parseInfo(raw string) *application.CacheStats {
	values := map[string]string{}

	var keys int64

	scanner := bufio.NewScanner(strings.NewReader(raw))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		key, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}

		// Keyspace: "db0:keys=12,expires=3,avg_ttl=0".
		if strings.HasPrefix(key, "db") {
			for _, field := range strings.Split(value, ",") {
				if name, count, ok := strings.Cut(field, "="); ok && name == "keys" {
					n, _ := strconv.ParseInt(count, 10, 64)
					keys += n
				}
			}

			continue
		}

		values[key] = value
	}

	integer := func(key string) int64 {
		n, _ := strconv.ParseInt(values[key], 10, 64)

		return n
	}

	stats := &application.CacheStats{
		Version:          values["redis_version"],
		UptimeSeconds:    integer("uptime_in_seconds"),
		ConnectedClients: integer("connected_clients"),
		UsedMemoryBytes:  integer("used_memory"),
		PeakMemoryBytes:  integer("used_memory_peak"),
		MaxMemoryBytes:   integer("maxmemory"),
		OpsPerSecond:     integer("instantaneous_ops_per_sec"),
		TotalCommands:    integer("total_commands_processed"),
		KeyspaceHits:     integer("keyspace_hits"),
		KeyspaceMisses:   integer("keyspace_misses"),
		EvictedKeys:      integer("evicted_keys"),
		ExpiredKeys:      integer("expired_keys"),
		Keys:             keys,
	}

	stats.Fragmentation, _ = strconv.ParseFloat(values["mem_fragmentation_ratio"], 64)

	if reads := stats.KeyspaceHits + stats.KeyspaceMisses; reads > 0 {
		ratio := float64(stats.KeyspaceHits) / float64(reads)
		stats.HitRatio = &ratio
	}

	return stats
}
