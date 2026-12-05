// Package auth memverifikasi JWT Supabase Auth (ES256/RS256 via JWKS, HS256 legacy via secret).
package auth

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

var ErrUnauthorized = errors.New("token tidak valid")

// Claims adalah identitas pengguna yang sudah terverifikasi.
type Claims struct {
	Sub   string
	Email string
}

// JSON menghasilkan klaim minimal untuk request.jwt.claims di Postgres (dipakai auth.uid()).
func (c *Claims) JSON() string {
	b, _ := json.Marshal(map[string]any{
		"sub": c.Sub, "email": c.Email, "role": "authenticated", "aud": "authenticated",
	})
	return string(b)
}

type Verifier struct {
	issuer  string
	secret  []byte
	jwksURL string
	client  *http.Client

	mu        sync.RWMutex
	keys      map[string]crypto.PublicKey
	fetchedAt time.Time
	lastTry   time.Time
}

func NewVerifier(supabaseURL, hmacSecret string) *Verifier {
	return &Verifier{
		issuer:  supabaseURL + "/auth/v1",
		secret:  []byte(hmacSecret),
		jwksURL: supabaseURL + "/auth/v1/.well-known/jwks.json",
		client:  &http.Client{Timeout: 5 * time.Second},
		keys:    map[string]crypto.PublicKey{},
	}
}

func (v *Verifier) Verify(raw string) (*Claims, error) {
	tok, err := jwt.Parse(raw, v.keyfunc,
		jwt.WithValidMethods([]string{"ES256", "RS256", "HS256"}),
		jwt.WithIssuer(v.issuer),
		jwt.WithAudience("authenticated"),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(5*time.Second),
	)
	if err != nil || !tok.Valid {
		return nil, ErrUnauthorized
	}
	mc, ok := tok.Claims.(jwt.MapClaims)
	if !ok {
		return nil, ErrUnauthorized
	}
	sub, _ := mc["sub"].(string)
	role, _ := mc["role"].(string)
	email, _ := mc["email"].(string)
	anon, _ := mc["is_anonymous"].(bool)
	if sub == "" || role != "authenticated" || anon {
		return nil, ErrUnauthorized
	}
	return &Claims{Sub: sub, Email: strings.ToLower(email)}, nil
}

func (v *Verifier) keyfunc(t *jwt.Token) (any, error) {
	switch t.Method.Alg() {
	case "HS256":
		if len(v.secret) == 0 {
			return nil, errors.New("HS256 tidak dikonfigurasi")
		}
		return v.secret, nil
	case "ES256", "RS256":
		kid, _ := t.Header["kid"].(string)
		if kid == "" {
			return nil, errors.New("kid kosong")
		}
		return v.lookup(kid)
	}
	return nil, errors.New("algoritma tidak didukung")
}

func (v *Verifier) lookup(kid string) (crypto.PublicKey, error) {
	v.mu.RLock()
	k, ok := v.keys[kid]
	stale := time.Since(v.fetchedAt) > 10*time.Minute
	v.mu.RUnlock()
	if ok && !stale {
		return k, nil
	}

	err := v.refresh()
	v.mu.RLock()
	defer v.mu.RUnlock()
	if k, ok = v.keys[kid]; ok {
		return k, nil
	}
	if err != nil {
		return nil, err
	}
	return nil, errors.New("kunci tidak ditemukan")
}

// refresh mengambil ulang JWKS, dibatasi maksimal sekali per 30 detik agar tidak bisa di-abuse.
func (v *Verifier) refresh() error {
	v.mu.Lock()
	if time.Since(v.lastTry) < 30*time.Second {
		v.mu.Unlock()
		return nil
	}
	v.lastTry = time.Now()
	v.mu.Unlock()

	resp, err := v.client.Get(v.jwksURL)
	if err != nil {
		return fmt.Errorf("ambil JWKS: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("JWKS status %d", resp.StatusCode)
	}

	var doc struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return fmt.Errorf("parse JWKS: %w", err)
	}

	keys := make(map[string]crypto.PublicKey, len(doc.Keys))
	for _, k := range doc.Keys {
		if k.Kid == "" {
			continue
		}
		if pk, err := parseKey(k); err == nil {
			keys[k.Kid] = pk
		}
	}

	v.mu.Lock()
	v.keys = keys
	v.fetchedAt = time.Now()
	v.mu.Unlock()
	return nil
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	N   string `json:"n"`
	E   string `json:"e"`
}

func parseKey(k jwk) (crypto.PublicKey, error) {
	enc := base64.RawURLEncoding
	switch k.Kty {
	case "EC":
		if k.Crv != "P-256" {
			return nil, fmt.Errorf("kurva %s tidak didukung", k.Crv)
		}
		x, err := enc.DecodeString(k.X)
		if err != nil {
			return nil, err
		}
		y, err := enc.DecodeString(k.Y)
		if err != nil {
			return nil, err
		}
		return &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}, nil
	case "RSA":
		n, err := enc.DecodeString(k.N)
		if err != nil {
			return nil, err
		}
		e, err := enc.DecodeString(k.E)
		if err != nil {
			return nil, err
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}, nil
	}
	return nil, fmt.Errorf("kty %s tidak didukung", k.Kty)
}
