package auth

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// ErrInvalidToken indica un token mal formado, vencido, de otro emisor o con firma no
// valida.
var ErrInvalidToken = errors.New("invalid access token")

// Claims es el contenido del token de acceso (ver la nota Identidad_Servicio de la
// boveda de Obsidian).
type Claims struct {
	Roles         []string `json:"roles"`
	EmailVerified bool     `json:"email_verified"`

	jwt.RegisteredClaims
}

// VerifierConfig configura la verificacion de tokens.
type VerifierConfig struct {
	// JWKSURL es la direccion del conjunto de claves publicas de identidad.
	JWKSURL string
	// Issuer es el emisor ("iss") que se espera. Debe coincidir con JWT_ISSUER de identidad.
	Issuer string
	// CacheTTL es cuanto tiempo se confia en las claves guardadas antes de volver a pedirlas.
	CacheTTL time.Duration
	// MinRefreshInterval limita con que frecuencia se vuelve a pedir el JWKS cuando llega
	// un "kid" desconocido, para que tokens falsos no inunden a identidad.
	MinRefreshInterval time.Duration
	// Leeway tolera un desfase de reloj entre servicios.
	Leeway time.Duration
	// HTTPClient es opcional (por defecto, uno con tiempo de espera de 5 s).
	HTTPClient *http.Client
}

// Verifier valida tokens de acceso EdDSA con las claves publicas de identidad. No
// necesita ningun secreto: la clave privada nunca sale de identidad.
type Verifier struct {
	cfg VerifierConfig

	mu          sync.RWMutex
	keys        map[string]ed25519.PublicKey
	fetchedAt   time.Time
	lastAttempt time.Time

	now func() time.Time
}

// NewVerifier crea el verificador. No consulta identidad al crearse: las claves se piden
// al primer uso, de modo que el servicio arranque aunque identidad no este disponible.
func NewVerifier(cfg VerifierConfig) *Verifier {
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = 5 * time.Minute
	}

	if cfg.MinRefreshInterval <= 0 {
		cfg.MinRefreshInterval = 10 * time.Second
	}

	if cfg.Leeway <= 0 {
		cfg.Leeway = 5 * time.Second
	}

	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 5 * time.Second}
	}

	return &Verifier{
		cfg:  cfg,
		keys: map[string]ed25519.PublicKey{},
		now:  time.Now,
	}
}

// Verify valida el token y devuelve al actor. Acepta solo EdDSA, exige emisor y
// expiracion y busca la clave por su "kid".
func (v *Verifier) Verify(ctx context.Context, tokenString string) (Actor, error) {
	claims := &Claims{}

	token, err := jwt.ParseWithClaims(
		tokenString,
		claims,
		func(token *jwt.Token) (any, error) {
			if token.Method != jwt.SigningMethodEdDSA {
				return nil, ErrInvalidToken
			}

			kid, _ := token.Header["kid"].(string)
			if kid == "" {
				return nil, ErrInvalidToken
			}

			return v.keyFor(ctx, kid)
		},
		jwt.WithValidMethods([]string{"EdDSA"}),
		jwt.WithIssuer(v.cfg.Issuer),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(v.cfg.Leeway),
		jwt.WithTimeFunc(v.now),
	)
	if err != nil || !token.Valid {
		return Actor{}, ErrInvalidToken
	}

	userID, err := uuid.Parse(claims.Subject)
	if err != nil {
		return Actor{}, ErrInvalidToken
	}

	roles := claims.Roles
	if roles == nil {
		roles = []string{}
	}

	return Actor{
		UserID:        userID,
		Roles:         roles,
		EmailVerified: claims.EmailVerified,
	}, nil
}

// keyFor devuelve la clave del "kid". Si la copia local esta vencida o el "kid" es
// desconocido (rotacion de claves), vuelve a pedir el JWKS.
func (v *Verifier) keyFor(ctx context.Context, kid string) (ed25519.PublicKey, error) {
	v.mu.RLock()
	key, found := v.keys[kid]
	fresh := v.now().Sub(v.fetchedAt) < v.cfg.CacheTTL
	v.mu.RUnlock()

	if found && fresh {
		return key, nil
	}

	if err := v.refresh(ctx); err != nil {
		// Con identidad caida se sigue usando la copia local si tiene la clave.
		if found {
			slog.WarnContext(ctx, "jwks refresh failed, using cached key", "error", err)

			return key, nil
		}

		slog.ErrorContext(ctx, "jwks refresh failed", "error", err)

		return nil, ErrInvalidToken
	}

	v.mu.RLock()
	defer v.mu.RUnlock()

	key, found = v.keys[kid]
	if !found {
		return nil, ErrInvalidToken
	}

	return key, nil
}

type jwksDocument struct {
	Keys []struct {
		KeyType   string `json:"kty"`
		Curve     string `json:"crv"`
		X         string `json:"x"`
		KeyID     string `json:"kid"`
		Algorithm string `json:"alg"`
	} `json:"keys"`
}

func (v *Verifier) refresh(ctx context.Context) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	// Otra peticion pudo actualizar mientras esperabamos el bloqueo.
	if v.now().Sub(v.lastAttempt) < v.cfg.MinRefreshInterval {
		return nil
	}

	v.lastAttempt = v.now()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, v.cfg.JWKSURL, nil)
	if err != nil {
		return fmt.Errorf("build jwks request: %w", err)
	}

	response, err := v.cfg.HTTPClient.Do(request)
	if err != nil {
		return fmt.Errorf("fetch jwks: %w", err)
	}

	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch jwks: unexpected status %d", response.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		return fmt.Errorf("read jwks: %w", err)
	}

	var document jwksDocument

	if err := json.Unmarshal(body, &document); err != nil {
		return fmt.Errorf("decode jwks: %w", err)
	}

	keys := make(map[string]ed25519.PublicKey, len(document.Keys))

	for _, entry := range document.Keys {
		if entry.KeyType != "OKP" || entry.Curve != "Ed25519" || entry.KeyID == "" {
			continue
		}

		raw, err := base64.RawURLEncoding.DecodeString(entry.X)
		if err != nil || len(raw) != ed25519.PublicKeySize {
			continue
		}

		keys[entry.KeyID] = ed25519.PublicKey(raw)
	}

	if len(keys) == 0 {
		return errors.New("jwks has no usable Ed25519 keys")
	}

	v.keys = keys
	v.fetchedAt = v.now()

	return nil
}
