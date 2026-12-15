package testsupport

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AlexCream/go-monitoring-service/internal/auth"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// Issuer es el emisor de los tokens de prueba.
const Issuer = "turismoapp-test"

// TokenIssuer emite tokens firmados como lo hace el servicio de identidad y publica su
// JWKS en un servidor de prueba.
type TokenIssuer struct {
	t       *testing.T
	private ed25519.PrivateKey
	kid     string
	server  *httptest.Server
}

// NewTokenIssuer crea un emisor con una clave nueva.
func NewTokenIssuer(t *testing.T) *TokenIssuer {
	t.Helper()

	issuer := &TokenIssuer{t: t}
	issuer.setKey()

	issuer.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		public := issuer.private.Public().(ed25519.PublicKey)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "OKP",
			"crv": "Ed25519",
			"x":   base64.RawURLEncoding.EncodeToString(public),
			"kid": issuer.kid,
			"use": "sig",
			"alg": "EdDSA",
		}}})
	}))

	t.Cleanup(issuer.server.Close)

	return issuer
}

func (i *TokenIssuer) setKey() {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		i.t.Fatalf("generar clave: %v", err)
	}

	i.private = private

	sum := sha256.Sum256(private.Public().(ed25519.PublicKey))
	i.kid = base64.RawURLEncoding.EncodeToString(sum[:])
}

// Rotate cambia la clave de firma (el JWKS publica la nueva).
func (i *TokenIssuer) Rotate() {
	i.setKey()
}

// Verifier devuelve un verificador configurado contra el JWKS de prueba.
func (i *TokenIssuer) Verifier() *auth.Verifier {
	return auth.NewVerifier(auth.VerifierConfig{
		JWKSURL:            i.server.URL,
		Issuer:             Issuer,
		MinRefreshInterval: time.Millisecond,
	})
}

// JWKSURL es la direccion del JWKS de prueba.
func (i *TokenIssuer) JWKSURL() string {
	return i.server.URL
}

// Token emite un token de acceso valido por 15 minutos.
func (i *TokenIssuer) Token(userID uuid.UUID, emailVerified bool, roles ...string) string {
	return i.TokenWith(userID, emailVerified, time.Now().Add(15*time.Minute), roles...)
}

// TokenWith emite un token con la expiracion indicada.
func (i *TokenIssuer) TokenWith(userID uuid.UUID, emailVerified bool, expires time.Time, roles ...string) string {
	i.t.Helper()

	if roles == nil {
		roles = []string{}
	}

	claims := auth.Claims{
		Roles:         roles,
		EmailVerified: emailVerified,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID.String(),
			Issuer:    Issuer,
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			ExpiresAt: jwt.NewNumericDate(expires),
			ID:        uuid.NewString(),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	token.Header["kid"] = i.kid

	signed, err := token.SignedString(i.private)
	if err != nil {
		i.t.Fatalf("firmar token: %v", err)
	}

	return signed
}

// Sign firma unos claims arbitrarios con la clave del emisor (para probar tokens
// defectuosos, por ejemplo sin expiracion).
func (i *TokenIssuer) Sign(claims jwt.Claims) string {
	i.t.Helper()

	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	token.Header["kid"] = i.kid

	signed, err := token.SignedString(i.private)
	if err != nil {
		i.t.Fatalf("firmar token: %v", err)
	}

	return signed
}

// Actor construye un actor sin pasar por tokens.
func Actor(roles ...string) auth.Actor {
	return auth.Actor{UserID: uuid.New(), Roles: roles, EmailVerified: true}
}
