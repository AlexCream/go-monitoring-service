// Package testsupport reune utilidades para las pruebas: base de datos de pruebas,
// emision de tokens y almacenamiento de objetos en memoria.
//
// Las pruebas de integracion se omiten si no hay DATABASE_URL. Apuntan a una base de
// pruebas (NO la de desarrollo): cada prueba vacia todas las tablas.
package testsupport

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/AlexCream/go-monitoring-service/internal/infrastructure/dbmigrate"
	"github.com/AlexCream/go-monitoring-service/internal/infrastructure/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

// lockKey es el identificador del bloqueo consultivo que serializa las pruebas de
// integracion entre paquetes (go test ejecuta los paquetes en paralelo).
const lockKey int64 = 7_300_301

var migrateOnce sync.Once

// Pool devuelve un pool sobre la base de pruebas, migrada y vacia. Mantiene un bloqueo
// durante toda la prueba para que otros paquetes no la vacien mientras corre.
func Pool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL no definida: se omite la prueba de integracion")
	}

	var migrateErr error

	migrateOnce.Do(func() {
		_, _, migrateErr = dbmigrate.Up(databaseURL)
	})

	if migrateErr != nil {
		t.Fatalf("migrar la base de pruebas: %v", migrateErr)
	}

	ctx := context.Background()

	pool, err := postgres.NewPool(ctx, databaseURL)
	if err != nil {
		t.Fatalf("conectar a la base de pruebas: %v", err)
	}

	lockConn, err := pool.Acquire(ctx)
	if err != nil {
		pool.Close()
		t.Fatalf("obtener conexion de bloqueo: %v", err)
	}

	if _, err := lockConn.Exec(ctx, "SELECT pg_advisory_lock($1)", lockKey); err != nil {
		lockConn.Release()
		pool.Close()
		t.Fatalf("tomar el bloqueo de pruebas: %v", err)
	}

	t.Cleanup(func() {
		_, _ = lockConn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", lockKey)
		lockConn.Release()
		pool.Close()
	})

	Truncate(t, pool)

	return pool
}

// Truncate vacia todas las tablas del servicio.
func Truncate(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	ctx := context.Background()

	rows, err := pool.Query(ctx, `
		SELECT quote_ident(tablename)
		FROM pg_tables
		WHERE schemaname = 'public'
		  AND tablename NOT IN ('schema_migrations', 'spatial_ref_sys')`)
	if err != nil {
		t.Fatalf("listar tablas: %v", err)
	}

	var tables []string

	for rows.Next() {
		var table string

		if err := rows.Scan(&table); err != nil {
			rows.Close()
			t.Fatalf("leer tabla: %v", err)
		}

		tables = append(tables, table)
	}

	rows.Close()

	if len(tables) == 0 {
		return
	}

	statement := "TRUNCATE "

	for i, table := range tables {
		if i > 0 {
			statement += ", "
		}

		statement += table
	}

	if _, err := pool.Exec(ctx, statement+" RESTART IDENTITY CASCADE"); err != nil {
		t.Fatalf("vaciar tablas: %v", err)
	}
}
