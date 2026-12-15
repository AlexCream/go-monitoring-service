// Package dbmigrate aplica las migraciones embebidas con golang-migrate.
package dbmigrate

import (
	"errors"
	"fmt"
	"strings"

	"github.com/AlexCream/go-monitoring-service/migrations"
	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5" // driver pgx5
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

// New abre un migrador sobre la base indicada por databaseURL (postgres://...). Quien lo
// recibe debe llamar a Close.
func New(databaseURL string) (*migrate.Migrate, error) {
	source, err := iofs.New(migrations.FS, ".")
	if err != nil {
		return nil, fmt.Errorf("open embedded migrations: %w", err)
	}

	m, err := migrate.NewWithSourceInstance("iofs", source, driverURL(databaseURL))
	if err != nil {
		return nil, fmt.Errorf("connect migrator: %w", err)
	}

	return m, nil
}

// driverURL adapta el esquema de la URL al nombre del driver pgx v5 de migrate.
func driverURL(databaseURL string) string {
	for _, scheme := range []string{"postgresql://", "postgres://"} {
		if strings.HasPrefix(databaseURL, scheme) {
			return "pgx5://" + strings.TrimPrefix(databaseURL, scheme)
		}
	}

	return databaseURL
}

// Up aplica todas las migraciones pendientes y devuelve la version resultante. Si no hay
// nada pendiente no es un error. golang-migrate toma un bloqueo en la base, por lo que
// varias instancias arrancando a la vez no se pisan.
func Up(databaseURL string) (version uint, applied bool, err error) {
	m, err := New(databaseURL)
	if err != nil {
		return 0, false, err
	}

	defer closeMigrator(m)

	err = m.Up()

	switch {
	case err == nil:
		applied = true

	case errors.Is(err, migrate.ErrNoChange):

	default:
		return 0, false, fmt.Errorf("apply migrations: %w", err)
	}

	version, dirty, err := m.Version()
	if err != nil {
		return 0, applied, fmt.Errorf("read version: %w", err)
	}

	if dirty {
		return version, applied, fmt.Errorf("database is in a dirty state at version %d", version)
	}

	return version, applied, nil
}

// Down revierte las ultimas steps migraciones.
func Down(databaseURL string, steps int) error {
	if steps <= 0 {
		return errors.New("steps must be greater than zero")
	}

	m, err := New(databaseURL)
	if err != nil {
		return err
	}

	defer closeMigrator(m)

	if err := m.Steps(-steps); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("revert migrations: %w", err)
	}

	return nil
}

// Version devuelve la version actual (0 si no hay ninguna aplicada).
func Version(databaseURL string) (version uint, dirty bool, err error) {
	m, err := New(databaseURL)
	if err != nil {
		return 0, false, err
	}

	defer closeMigrator(m)

	version, dirty, err = m.Version()
	if errors.Is(err, migrate.ErrNilVersion) {
		return 0, false, nil
	}

	return version, dirty, err
}

// Force fija la version sin ejecutar SQL (para salir de un estado "dirty" tras corregir
// a mano una migracion fallida).
func Force(databaseURL string, version int) error {
	m, err := New(databaseURL)
	if err != nil {
		return err
	}

	defer closeMigrator(m)

	return m.Force(version)
}

func closeMigrator(m *migrate.Migrate) {
	_, _ = m.Close()
}
