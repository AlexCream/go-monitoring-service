package auth_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AlexCream/go-monitoring-service/internal/auth"
	"github.com/AlexCream/go-monitoring-service/internal/testsupport"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func TestVerifyAcceptsValidToken(t *testing.T) {
	issuer := testsupport.NewTokenIssuer(t)
	verifier := issuer.Verifier()
	userID := uuid.New()

	actor, err := verifier.Verify(context.Background(), issuer.Token(userID, true, auth.RoleEditor, auth.RoleTourist))
	if err != nil {
		t.Fatalf("token valido rechazado: %v", err)
	}

	if actor.UserID != userID {
		t.Errorf("UserID = %s, se esperaba %s", actor.UserID, userID)
	}

	if !actor.Has(auth.RoleEditor) || !actor.Has(auth.RoleTourist) || actor.Has(auth.RoleAdministrator) {
		t.Errorf("roles inesperados: %v", actor.Roles)
	}

	if !actor.EmailVerified {
		t.Error("email_verified deberia ser true")
	}
}

func TestVerifyRejectsExpiredToken(t *testing.T) {
	issuer := testsupport.NewTokenIssuer(t)

	token := issuer.TokenWith(uuid.New(), true, time.Now().Add(-time.Minute))

	if _, err := issuer.Verifier().Verify(context.Background(), token); err == nil {
		t.Fatal("un token vencido debio rechazarse")
	}
}

func TestVerifyRejectsWrongIssuer(t *testing.T) {
	issuer := testsupport.NewTokenIssuer(t)

	verifier := auth.NewVerifier(auth.VerifierConfig{
		JWKSURL: issuer.JWKSURL(),
		Issuer:  "otro-emisor",
	})

	if _, err := verifier.Verify(context.Background(), issuer.Token(uuid.New(), true)); err == nil {
		t.Fatal("un emisor distinto debio rechazarse")
	}
}

func TestVerifyRejectsTokenSignedWithAnotherKey(t *testing.T) {
	issuer := testsupport.NewTokenIssuer(t)
	attacker := testsupport.NewTokenIssuer(t)

	// El atacante firma con su clave; el kid no existe en el JWKS de identidad.
	if _, err := issuer.Verifier().Verify(context.Background(), attacker.Token(uuid.New(), true, auth.RoleAdministrator)); err == nil {
		t.Fatal("un token firmado con otra clave debio rechazarse")
	}
}

func TestVerifyRejectsNoneAndHMAC(t *testing.T) {
	issuer := testsupport.NewTokenIssuer(t)
	verifier := issuer.Verifier()

	claims := auth.Claims{
		Roles: []string{auth.RoleAdministrator},
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   uuid.NewString(),
			Issuer:    testsupport.Issuer,
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}

	none, err := jwt.NewWithClaims(jwt.SigningMethodNone, claims).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}

	hmacToken := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	hmacToken.Header["kid"] = "cualquiera"

	hmacSigned, err := hmacToken.SignedString([]byte("secreto"))
	if err != nil {
		t.Fatal(err)
	}

	for name, token := range map[string]string{"none": none, "hs256": hmacSigned, "vacio": "", "basura": "no.es.jwt"} {
		if _, err := verifier.Verify(context.Background(), token); err == nil {
			t.Errorf("%s: debio rechazarse", name)
		}
	}
}

func TestVerifyRequiresExpiration(t *testing.T) {
	issuer := testsupport.NewTokenIssuer(t)

	// Token con la clave correcta pero sin "exp": un token sin vencimiento no debe aceptarse.
	token := issuer.Sign(auth.Claims{
		Roles: []string{auth.RoleAdministrator},
		RegisteredClaims: jwt.RegisteredClaims{
			Subject: uuid.NewString(),
			Issuer:  testsupport.Issuer,
		},
	})

	if _, err := issuer.Verifier().Verify(context.Background(), token); err == nil {
		t.Fatal("un token sin expiracion debio rechazarse")
	}
}

func TestVerifyRefreshesJWKSOnKeyRotation(t *testing.T) {
	issuer := testsupport.NewTokenIssuer(t)
	verifier := issuer.Verifier()

	if _, err := verifier.Verify(context.Background(), issuer.Token(uuid.New(), true)); err != nil {
		t.Fatalf("token inicial: %v", err)
	}

	issuer.Rotate()

	// El kid nuevo es desconocido: el verificador debe volver a pedir el JWKS.
	time.Sleep(5 * time.Millisecond)

	if _, err := verifier.Verify(context.Background(), issuer.Token(uuid.New(), true)); err != nil {
		t.Fatalf("token firmado con la clave rotada: %v", err)
	}
}

func TestVerifyDoesNotHammerIdentityWithUnknownKeys(t *testing.T) {
	var requests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	verifier := auth.NewVerifier(auth.VerifierConfig{
		JWKSURL:            server.URL,
		Issuer:             testsupport.Issuer,
		MinRefreshInterval: time.Hour,
	})

	attacker := testsupport.NewTokenIssuer(t)

	for i := 0; i < 20; i++ {
		_, _ = verifier.Verify(context.Background(), attacker.Token(uuid.New(), true))
	}

	if got := requests.Load(); got > 1 {
		t.Errorf("se pidio el JWKS %d veces, se esperaba 1 (limite de recarga)", got)
	}
}

func TestVerifyServiceStartsWithoutIdentity(t *testing.T) {
	// NewVerifier no debe consultar a identidad: el servicio arranca aunque este caida.
	var requests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	}))
	defer server.Close()

	auth.NewVerifier(auth.VerifierConfig{JWKSURL: server.URL, Issuer: testsupport.Issuer})

	if requests.Load() != 0 {
		t.Fatal("NewVerifier no debe hacer peticiones")
	}
}

func TestActorHelpers(t *testing.T) {
	actor := auth.Actor{Roles: []string{auth.RoleTourist, auth.RolePropietary}}

	if actor.IsStaff() {
		t.Error("TOURIST + PROPIETARY no es personal interno")
	}

	if !(auth.Actor{Roles: []string{auth.RoleSupport}}).IsStaff() {
		t.Error("SUPPORT es personal interno")
	}

	if (auth.Actor{}).Has() {
		t.Error("Has() sin roles no debe ser verdadero")
	}
}
