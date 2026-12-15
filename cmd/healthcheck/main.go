// Comprueba que el servicio responde en /health. Lo usa el HEALTHCHECK del contenedor
// (la imagen final no incluye curl ni shell).
//
// Sale con codigo 0 si /health responde 200 y con 1 en cualquier otro caso.
package main

import (
	"net/http"
	"os"
	"time"
)

func main() {
	port := os.Getenv("PORT")

	if port == "" {
		port = "50312"
	}

	client := http.Client{Timeout: 3 * time.Second}

	response, err := client.Get("http://127.0.0.1:" + port + "/health")
	if err != nil {
		os.Exit(1)
	}

	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		os.Exit(1)
	}
}
