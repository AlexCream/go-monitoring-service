// Package middleware reune los filtros HTTP comunes: autenticacion, CORS, IP del cliente
// y limite de peticiones.
package middleware

import (
	"context"
	"net/http"
	"strings"

	"github.com/AlexCream/go-monitoring-service/internal/auth"
	"github.com/AlexCream/go-monitoring-service/internal/httpx"
)

type contextKey struct{}

var actorKey contextKey

// TokenVerifier es implementado por auth.Verifier.
type TokenVerifier interface {
	Verify(ctx context.Context, token string) (auth.Actor, error)
}

// ContextWithActor guarda al usuario autenticado en el contexto.
func ContextWithActor(ctx context.Context, actor auth.Actor) context.Context {
	return context.WithValue(ctx, actorKey, actor)
}

// ActorFromContext devuelve al usuario autenticado, si existe.
func ActorFromContext(ctx context.Context) (auth.Actor, bool) {
	actor, ok := ctx.Value(actorKey).(auth.Actor)

	return actor, ok
}

// bearerToken extrae el token de "Authorization: Bearer <jwt>".
func bearerToken(r *http.Request) (string, bool) {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	token = strings.TrimSpace(token)

	if !found || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", false
	}

	return token, true
}

// RequireAuth exige un token de acceso valido y deja al actor en el contexto. Los roles
// salen del propio token (se verifica sin consultar a identidad): un cambio de rol llega
// aqui cuando el token expira (maximo 15 minutos, COM-RN-21).
func RequireAuth(verifier TokenVerifier) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := bearerToken(r)
			if !ok {
				writeUnauthorized(w, "missing_token", "Missing or malformed Authorization header")

				return
			}

			actor, err := verifier.Verify(r.Context(), token)
			if err != nil {
				writeUnauthorized(w, "invalid_token", "Invalid or expired access token")

				return
			}

			next.ServeHTTP(w, r.WithContext(ContextWithActor(r.Context(), actor)))
		})
	}
}

// OptionalAuth identifica al usuario si envia un token valido, pero deja pasar las
// peticiones anonimas. Un token presente pero invalido se rechaza (no se ignora en
// silencio, para que el cliente note que su sesion vencio).
func OptionalAuth(verifier TokenVerifier) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "" {
				next.ServeHTTP(w, r)

				return
			}

			token, ok := bearerToken(r)
			if !ok {
				writeUnauthorized(w, "missing_token", "Missing or malformed Authorization header")

				return
			}

			actor, err := verifier.Verify(r.Context(), token)
			if err != nil {
				writeUnauthorized(w, "invalid_token", "Invalid or expired access token")

				return
			}

			next.ServeHTTP(w, r.WithContext(ContextWithActor(r.Context(), actor)))
		})
	}
}

// RequireRole exige que el actor tenga alguno de los roles. Va despues de RequireAuth.
func RequireRole(roles ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			actor, ok := ActorFromContext(r.Context())
			if !ok {
				writeUnauthorized(w, "unauthorized", "Authentication required")

				return
			}

			if !actor.Has(roles...) {
				httpx.WriteError(
					w,
					http.StatusForbidden,
					"forbidden",
					"You do not have permission to perform this action",
				)

				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

func writeUnauthorized(w http.ResponseWriter, code, message string) {
	w.Header().Set("WWW-Authenticate", "Bearer")

	httpx.WriteError(w, http.StatusUnauthorized, code, message)
}
