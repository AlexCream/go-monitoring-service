package application

import "testing"

func TestDetectLevel(t *testing.T) {
	for message, want := range map[string]string{
		// Servicios Go (log y slog).
		"2026/11/03 10:00:00 INFO request served path=/health":           LevelInfo,
		"2026/11/03 10:00:00 WARN jwks refresh failed, using cached key": LevelWarn,
		"2026/11/03 10:00:00 ERROR internal error method=GET":            LevelError,
		"2026/11/03 10:00:00 INFO record view metric error=timeout":      LevelInfo,
		"time=2026-11-03T10:00:00Z level=DEBUG msg=tick":                 LevelDebug,
		"2026/11/03 10:00:00 TurismoApp content API listening on :50311": LevelUnknown,
		// Servicios Go con registros JSON (COM-RNF-OBS-02).
		`{"time":"2026-11-27T10:00:00Z","level":"INFO","msg":"http request","status":200}`:            LevelInfo,
		`{"time":"2026-11-27T10:00:00Z","level":"WARN","msg":"security: forbidden","request_id":"a"}`: LevelWarn,
		`{"time":"2026-11-27T10:00:00Z","level":"ERROR","msg":"internal error"}`:                      LevelError,
		`{"time":"2026-11-27T10:00:00Z","level":"DEBUG","msg":"tick"}`:                                LevelDebug,
		`{"time":"2026-11-27T10:00:00Z","level":"WARN+2","msg":"casi error"}`:                         LevelWarn,
		`{"time":"2026-11-27T10:00:00Z","msg":"INFO sin campo level","error":"x"}`:                    LevelInfo,
		`{"msg":"mensaje con error pero nivel info","level":"INFO"}`:                                  LevelInfo,
		// PostgreSQL.
		"2026-11-03 10:00:00.000 UTC [1] LOG:  database system is ready to accept connections": LevelInfo,
		"2026-11-03 10:00:00.000 UTC [42] ERROR:  relation \"x\" does not exist":               LevelError,
		"2026-11-03 10:00:00.000 UTC [42] FATAL:  password authentication failed":              LevelError,
		"2026-11-03 10:00:00.000 UTC [42] WARNING:  there is no transaction in progress":       LevelWarn,
		// Redis.
		"1:M 03 Nov 2026 10:00:00.000 * Ready to accept connections tcp":            LevelInfo,
		"1:M 03 Nov 2026 10:00:00.000 # WARNING Memory overcommit must be enabled!": LevelWarn,
		"1:C 03 Nov 2026 10:00:00.000 . Debug message":                              LevelDebug,
		"1:M 03 Nov 2026 10:00:00.000 - Accepted 172.18.0.5:41234":                  LevelInfo,
		"": LevelUnknown,
	} {
		if got := DetectLevel(message); got != want {
			t.Errorf("DetectLevel(%q) = %s, want %s", message, got, want)
		}
	}
}
