// Package apperr define los errores de la aplicacion con un codigo estable.
//
// La capa de aplicacion devuelve estos errores y la de transporte los traduce al estado
// HTTP segun su Kind y al formato comun { "error": { "code", "message" } }
// (COM-RNF-COM-03). Dos errores son iguales (errors.Is) si tienen el mismo codigo, de
// modo que las pruebas y los llamadores comparan contra la variable del paquete.
package apperr

import "errors"

// Kind clasifica el error sin depender de HTTP.
type Kind int

const (
	// KindInvalid: la entrada no cumple las reglas (400).
	KindInvalid Kind = iota + 1
	// KindUnauthorized: falta una sesion valida (401).
	KindUnauthorized
	// KindForbidden: hay sesion pero no permiso (403).
	KindForbidden
	// KindNotFound: el recurso no existe o no es visible para quien pregunta (404).
	KindNotFound
	// KindConflict: el estado actual impide la operacion (409).
	KindConflict
	// KindTooLarge: el contenido recibido excede el limite (413).
	KindTooLarge
	// KindUnsupported: el tipo de contenido no esta permitido (415).
	KindUnsupported
	// KindUnavailable: un servicio del que se depende no responde (503).
	KindUnavailable
)

// Error es un error de aplicacion con codigo estable.
type Error struct {
	Kind    Kind
	Code    string
	Message string
}

func (e *Error) Error() string {
	return e.Code + ": " + e.Message
}

// Is permite errors.Is(err, ErrX) comparando por codigo.
func (e *Error) Is(target error) bool {
	other, ok := target.(*Error)

	return ok && other.Code == e.Code
}

// WithMessage devuelve una copia con otro mensaje y el mismo codigo, para dar detalle
// (por ejemplo, que campo es invalido) sin perder la identidad del error.
func (e *Error) WithMessage(message string) *Error {
	copy := *e
	copy.Message = message

	return &copy
}

func newError(kind Kind, code, message string) *Error {
	return &Error{Kind: kind, Code: code, Message: message}
}

// Invalid crea un error de entrada invalida.
func Invalid(code, message string) *Error { return newError(KindInvalid, code, message) }

// Unauthorized crea un error de falta de sesion.
func Unauthorized(code, message string) *Error { return newError(KindUnauthorized, code, message) }

// Forbidden crea un error de falta de permiso.
func Forbidden(code, message string) *Error { return newError(KindForbidden, code, message) }

// NotFound crea un error de recurso inexistente.
func NotFound(code, message string) *Error { return newError(KindNotFound, code, message) }

// Conflict crea un error de conflicto con el estado actual.
func Conflict(code, message string) *Error { return newError(KindConflict, code, message) }

// TooLarge crea un error de contenido demasiado grande.
func TooLarge(code, message string) *Error { return newError(KindTooLarge, code, message) }

// Unsupported crea un error de tipo de contenido no permitido.
func Unsupported(code, message string) *Error { return newError(KindUnsupported, code, message) }

// Unavailable crea un error de servicio no disponible.
func Unavailable(code, message string) *Error { return newError(KindUnavailable, code, message) }

// As extrae un *Error de la cadena de errores.
func As(err error) (*Error, bool) {
	var appErr *Error

	if errors.As(err, &appErr) {
		return appErr, true
	}

	return nil, false
}

// Validation es el error generico de validacion; WithMessage indica el detalle.
var Validation = Invalid("invalid_input", "Invalid input")
