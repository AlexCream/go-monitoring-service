// Package page contiene la paginacion comun de los listados (COM-RNF-REN-04).
package page

const (
	// DefaultLimit es el tamano de pagina cuando el cliente no lo indica.
	DefaultLimit = 20
	// MaxLimit es el maximo que se permite pedir en una pagina.
	MaxLimit = 100
)

// Request es la pagina pedida.
type Request struct {
	Limit  int
	Offset int
}

// Normalize ajusta valores fuera de rango: el limite entre 1 y MaxLimit y el
// desplazamiento no negativo.
func (r Request) Normalize() Request {
	if r.Limit <= 0 {
		r.Limit = DefaultLimit
	}

	if r.Limit > MaxLimit {
		r.Limit = MaxLimit
	}

	if r.Offset < 0 {
		r.Offset = 0
	}

	return r
}

// Result es una pagina de resultados con el total que cumple el filtro.
type Result[T any] struct {
	Items  []T `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

// New arma el resultado; Items nunca es nil para que el JSON lleve [] y no null.
func New[T any](items []T, total int, req Request) Result[T] {
	if items == nil {
		items = []T{}
	}

	req = req.Normalize()

	return Result[T]{Items: items, Total: total, Limit: req.Limit, Offset: req.Offset}
}
