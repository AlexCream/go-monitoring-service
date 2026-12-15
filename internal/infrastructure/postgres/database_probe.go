package postgres

import (
	"context"

	"github.com/AlexCream/go-monitoring-service/internal/monitor/application"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DatabaseProbe lee el estado de PostgreSQL desde sus vistas de estadisticas. Nunca lee
// el texto de las consultas ni datos de las tablas.
type DatabaseProbe struct {
	pool *pgxpool.Pool
}

var _ application.Probe[application.DatabaseStats] = (*DatabaseProbe)(nil)

// NewDatabaseProbe crea la sonda sobre la conexion del monitor.
func NewDatabaseProbe(pool *pgxpool.Pool) *DatabaseProbe {
	return &DatabaseProbe{pool: pool}
}

// Stats devuelve la version, las conexiones y la actividad de cada base de datos. Las
// cifras de actividad son acumuladas desde que arranco PostgreSQL (started_at).
func (p *DatabaseProbe) Stats(ctx context.Context) (*application.DatabaseStats, error) {
	stats := application.DatabaseStats{Connections: map[string]int{}, Databases: []application.DatabaseActivity{}}

	var longest *float64

	err := p.pool.QueryRow(ctx, `
		SELECT current_setting('server_version'),
		       pg_postmaster_start_time(),
		       current_setting('max_connections')::int,
		       (SELECT EXTRACT(EPOCH FROM max(now() - query_start))::float8
		        FROM pg_stat_activity
		        WHERE state = 'active' AND backend_type = 'client backend' AND pid <> pg_backend_pid())`,
	).Scan(&stats.Version, &stats.StartedAt, &stats.MaxConnections, &longest)
	if err != nil {
		return nil, err
	}

	stats.StartedAt = stats.StartedAt.UTC()

	if longest != nil {
		stats.LongestQuerySecs = *longest
	}

	rows, err := p.pool.Query(ctx, `
		SELECT COALESCE(state, 'unknown'), COUNT(*)
		FROM pg_stat_activity
		WHERE backend_type = 'client backend'
		GROUP BY 1`)
	if err != nil {
		return nil, err
	}

	for rows.Next() {
		var (
			state string
			count int
		)

		if err := rows.Scan(&state, &count); err != nil {
			rows.Close()

			return nil, err
		}

		stats.Connections[state] = count
	}

	rows.Close()

	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = p.pool.Query(ctx, `
		SELECT datname, pg_database_size(datname), numbackends, xact_commit, xact_rollback,
		       CASE WHEN blks_hit + blks_read > 0
		            THEN blks_hit::float8 / (blks_hit + blks_read) END,
		       deadlocks, temp_bytes
		FROM pg_stat_database
		WHERE datname IS NOT NULL AND datname NOT IN ('template0', 'template1')
		ORDER BY datname`)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	for rows.Next() {
		var db application.DatabaseActivity

		if err := rows.Scan(&db.Name, &db.SizeBytes, &db.Connections, &db.Commits, &db.Rollbacks,
			&db.CacheHitRatio, &db.Deadlocks, &db.TempBytes); err != nil {
			return nil, err
		}

		stats.Databases = append(stats.Databases, db)
	}

	return &stats, rows.Err()
}
