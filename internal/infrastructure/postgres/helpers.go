package postgres

import (
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// Codigos de error de PostgreSQL que la aplicacion traduce.
const (
	pgUniqueViolation     = "23505"
	pgForeignKeyViolation = "23503"
	pgCheckViolation      = "23514"
)

func pgErrorCode(err error) string {
	var pgErr *pgconn.PgError

	if errors.As(err, &pgErr) {
		return pgErr.Code
	}

	return ""
}

func isUniqueViolation(err error) bool {
	return pgErrorCode(err) == pgUniqueViolation
}

func isForeignKeyViolation(err error) bool {
	return pgErrorCode(err) == pgForeignKeyViolation
}

func isCheckViolation(err error) bool {
	return pgErrorCode(err) == pgCheckViolation
}

// constraintName devuelve el nombre de la restriccion que fallo, si lo hay.
func constraintName(err error) string {
	var pgErr *pgconn.PgError

	if errors.As(err, &pgErr) {
		return pgErr.ConstraintName
	}

	return ""
}

// queryBuilder arma consultas con filtros opcionales y parametros posicionales. En las
// condiciones cada ? se reemplaza por el siguiente $n, de modo que nunca se concatenan
// valores del usuario en el SQL.
type queryBuilder struct {
	conditions []string
	args       []any
}

// arg registra un valor y devuelve su marcador ($n).
func (q *queryBuilder) arg(value any) string {
	q.args = append(q.args, value)

	return "$" + strconv.Itoa(len(q.args))
}

// add agrega una condicion; cada ? se enlaza al valor correspondiente de values.
func (q *queryBuilder) add(condition string, values ...any) {
	var out strings.Builder

	next := 0

	for _, r := range condition {
		if r != '?' {
			out.WriteRune(r)

			continue
		}

		out.WriteString(q.arg(values[next]))

		next++
	}

	q.conditions = append(q.conditions, out.String())
}

// where devuelve " WHERE a AND b" o "" si no hay condiciones.
func (q *queryBuilder) where() string {
	if len(q.conditions) == 0 {
		return ""
	}

	return " WHERE " + strings.Join(q.conditions, " AND ")
}

// likePattern prepara un texto para ILIKE/LIKE: escapa los comodines del usuario.
func likePattern(text string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

	return "%" + replacer.Replace(text) + "%"
}
