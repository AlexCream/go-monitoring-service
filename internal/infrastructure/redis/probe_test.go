package redis

import "testing"

func TestParseInfo(t *testing.T) {
	stats := parseInfo("# Server\r\nredis_version:7.4.1\r\nuptime_in_seconds:3600\r\n\r\n" +
		"# Clients\r\nconnected_clients:5\r\n# Memory\r\nused_memory:1048576\r\nused_memory_peak:2097152\r\n" +
		"maxmemory:0\r\nmem_fragmentation_ratio:1.25\r\n# Stats\r\ninstantaneous_ops_per_sec:12\r\n" +
		"total_commands_processed:900\r\nkeyspace_hits:30\r\nkeyspace_misses:10\r\nevicted_keys:0\r\nexpired_keys:4\r\n" +
		"# Keyspace\r\ndb0:keys=12,expires=3,avg_ttl=0\r\ndb1:keys=3,expires=0,avg_ttl=0\r\n")

	if stats.Version != "7.4.1" || stats.UptimeSeconds != 3600 || stats.ConnectedClients != 5 {
		t.Errorf("server: %+v", stats)
	}

	if stats.UsedMemoryBytes != 1<<20 || stats.PeakMemoryBytes != 2<<20 || stats.Fragmentation != 1.25 {
		t.Errorf("memory: %+v", stats)
	}

	if stats.Keys != 15 || stats.HitRatio == nil || *stats.HitRatio != 0.75 || stats.OpsPerSecond != 12 {
		t.Errorf("stats: %+v", stats)
	}

	if empty := parseInfo(""); empty.HitRatio != nil {
		t.Errorf("no reads: %+v", empty)
	}
}
