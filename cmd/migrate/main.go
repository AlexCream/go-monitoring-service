// Aplica las migraciones de la base de datos del servicio (embebidas en el binario).
//
//	migrate up              aplica todas las migraciones pendientes
//	migrate down <n>        revierte las ultimas n migraciones (pide --yes)
//	migrate version         muestra la version actual
//	migrate force <version> fija la version (solo para salir de un estado "dirty")
//
// La conexion se toma de DATABASE_URL. Dentro de la imagen del contenedor:
//
//	docker run --rm --env-file .env <imagen> /migrate up
package main

import (
	"fmt"
	"log"
	"os"
	"strconv"

	"github.com/AlexCream/go-monitoring-service/internal/infrastructure/dbmigrate"
)

func usage() {
	fmt.Fprintln(os.Stderr, "uso: migrate up | down <n> --yes | version | force <version>")
	os.Exit(2)
}

func main() {
	databaseURL := os.Getenv("DATABASE_URL")

	if databaseURL == "" {
		log.Fatal("DATABASE_URL is not defined")
	}

	if len(os.Args) < 2 {
		usage()
	}

	switch os.Args[1] {
	case "up":
		version, applied, err := dbmigrate.Up(databaseURL)
		if err != nil {
			log.Fatal(err)
		}

		if applied {
			log.Printf("migraciones aplicadas; version actual: %d", version)
		} else {
			log.Printf("sin cambios; version actual: %d", version)
		}

	case "down":
		if len(os.Args) < 3 {
			usage()
		}

		steps, err := strconv.Atoi(os.Args[2])
		if err != nil || steps <= 0 {
			log.Fatal("down necesita un numero de migraciones mayor que cero")
		}

		// Revertir borra tablas y datos: se exige confirmacion explicita.
		if len(os.Args) < 4 || os.Args[3] != "--yes" {
			log.Fatal("revertir migraciones puede borrar datos: repite el comando con --yes")
		}

		if err := dbmigrate.Down(databaseURL, steps); err != nil {
			log.Fatal(err)
		}

		log.Printf("revertidas %d migracion(es)", steps)

	case "version":
		version, dirty, err := dbmigrate.Version(databaseURL)
		if err != nil {
			log.Fatal(err)
		}

		fmt.Printf("version=%d dirty=%t\n", version, dirty)

	case "force":
		if len(os.Args) < 3 {
			usage()
		}

		version, err := strconv.Atoi(os.Args[2])
		if err != nil {
			log.Fatal("force necesita un numero de version")
		}

		if err := dbmigrate.Force(databaseURL, version); err != nil {
			log.Fatal(err)
		}

		log.Printf("version fijada en %d", version)

	default:
		usage()
	}
}
