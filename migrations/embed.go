// Package migrations embebe los archivos SQL de migracion en el binario, para que la
// imagen del contenedor sea autosuficiente (no necesita copiar la carpeta ni instalar
// la herramienta migrate).
package migrations

import "embed"

// FS contiene los archivos NNNNNN_nombre.up.sql y NNNNNN_nombre.down.sql.
//
//go:embed *.sql
var FS embed.FS
