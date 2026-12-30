// Package oidc signs GitHub-compatible job OIDC tokens and exposes the
// issuer discovery/JWKS documents. Keys are loaded only from an explicit
// operator-provided PEM file: there is no ephemeral-key fallback.
package oidc

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
)

// Claims is the standard GitHub Actions job OIDC claim set.
type Claims struct {
	Iss         string `json:"iss"`
	Sub         string `json:"sub"`
	Aud         string `json:"aud"`
	Iat         int64  `json:"iat"`
	Exp         int64  `json:"exp"`
	Jti         string `json:"jti"`
	Repository  string `json:"repository"`
	Ref         string `json:"ref"`
	Sha         string `json:"sha"`
	Actor       string `json:"actor"`
	Workflow    string `json:"workflow,omitempty"`
	Environment string `json:"environment,omitempty"`
	RunID       string `json:"run_id"`
	RunNumber   int    `json:"run_number"`
}

// Issuer signs job tokens with one configured RSA (RS256) or P-256 EC
// (ES256) key and serves matching JWKS metadata.
type Issuer struct {
	issuer string
	alg    string
	kid    string
	signer crypto.Signer
	jwk    jwk
}

type jwk struct {
	Kty string `json:"kty"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	N   string `json:"n,omitempty"`
	E   string `json:"e,omitempty"`
	Crv string `json:"crv,omitempty"`
	X   string `json:"x,omitempty"`
	Y   string `json:"y,omitempty"`
}

type discoveryDoc struct {
	Issuer                           string   `json:"issuer"`
	JwksURI                          string   `json:"jwks_uri"`
	SubjectTypesSupported            []string `json:"subject_types_supported"`
	IDTokenSigningAlgValuesSupported []string `json:"id_token_signing_alg_values_supported"`
	ResponseTypesSupported           []string `json:"response_types_supported"`
	ClaimsSupported                  []string `json:"claims_supported"`
}

// Load reads a PEM private key (PKCS#1 RSA, SEC1 EC or PKCS#8) and builds an
// issuer for issuerURL.
func Load(keyFile, issuerURL string) (*Issuer, error) {
	if strings.TrimSpace(keyFile) == "" {
		return nil, errors.New("OIDC issuer key file is required")
	}
	data, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("read OIDC issuer key: %w", err)
	}
	signer, err := parsePrivateKeyPEM(data)
	if err != nil {
		return nil, err
	}
	return New(issuerURL, signer)
}

// New builds an issuer over an already-parsed private key. Only RSA keys of
// at least 2048 bits (RS256) and P-256 EC keys (ES256) are accepted.
func New(issuerURL string, signer crypto.Signer) (*Issuer, error) {
	issuerURL = strings.TrimRight(strings.TrimSpace(issuerURL), "/")
	if issuerURL == "" {
		return nil, errors.New("OIDC issuer URL is required")
	}
	if signer == nil {
		return nil, errors.New("OIDC signing key is required")
	}
	out := &Issuer{issuer: issuerURL, signer: signer}
	switch key := signer.(type) {
	case *rsa.PrivateKey:
		if key.N == nil || key.N.BitLen() < 2048 {
			return nil, errors.New("OIDC RSA key must be at least 2048 bits")
		}
		out.alg = "RS256"
		n := base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes())
		e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.PublicKey.E)).Bytes())
		out.jwk = jwk{Kty: "RSA", Use: "sig", Alg: out.alg, N: n, E: e}
		out.kid = thumbprint(fmt.Sprintf(`{"e":"%s","kty":"RSA","n":"%s"}`, e, n))
	case *ecdsa.PrivateKey:
		if key.Curve != elliptic.P256() {
			return nil, errors.New("OIDC EC key must use curve P-256 (ES256)")
		}
		out.alg = "ES256"
		x := key.PublicKey.X.FillBytes(make([]byte, 32))
		y := key.PublicKey.Y.FillBytes(make([]byte, 32))
		xs := base64.RawURLEncoding.EncodeToString(x)
		ys := base64.RawURLEncoding.EncodeToString(y)
		out.jwk = jwk{Kty: "EC", Use: "sig", Alg: out.alg, Crv: "P-256", X: xs, Y: ys}
		out.kid = thumbprint(fmt.Sprintf(`{"crv":"P-256","kty":"EC","x":"%s","y":"%s"}`, xs, ys))
	default:
		return nil, fmt.Errorf("OIDC signing key type %T is not supported", signer)
	}
	out.jwk.Kid = out.kid
	return out, nil
}

func parsePrivateKeyPEM(data []byte) (crypto.Signer, error) {
	rest := data
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		var key any
		var err error
		switch block.Type {
		case "RSA PRIVATE KEY":
			key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
		case "EC PRIVATE KEY":
			key, err = x509.ParseECPrivateKey(block.Bytes)
		case "PRIVATE KEY":
			key, err = x509.ParsePKCS8PrivateKey(block.Bytes)
		default:
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("parse OIDC private key: %w", err)
		}
		switch k := key.(type) {
		case *rsa.PrivateKey:
			return k, nil
		case *ecdsa.PrivateKey:
			return k, nil
		default:
			return nil, fmt.Errorf("OIDC private key type %T is not supported", key)
		}
	}
	return nil, errors.New("no supported PEM private key found")
}

func thumbprint(canonicalJWK string) string {
	sum := sha256.Sum256([]byte(canonicalJWK))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Issuer returns the configured issuer URL.
func (i *Issuer) Issuer() string { return i.issuer }

// Alg returns the JWT signing algorithm (RS256 or ES256).
func (i *Issuer) Alg() string { return i.alg }

// KeyID returns the public JWK thumbprint used as kid.
func (i *Issuer) KeyID() string { return i.kid }

// JWKS returns the public JSON Web Key Set document.
func (i *Issuer) JWKS() []byte {
	b, _ := json.Marshal(struct {
		Keys []jwk `json:"keys"`
	}{Keys: []jwk{i.jwk}})
	return b
}

// Discovery returns the OpenID Connect discovery document.
func (i *Issuer) Discovery() []byte {
	b, _ := json.Marshal(discoveryDoc{
		Issuer:                           i.issuer,
		JwksURI:                          i.issuer + "/.well-known/jwks.json",
		SubjectTypesSupported:            []string{"public"},
		IDTokenSigningAlgValuesSupported: []string{i.alg},
		ResponseTypesSupported:           []string{"id_token"},
		ClaimsSupported: []string{
			"iss", "sub", "aud", "iat", "exp", "jti", "repository", "ref",
			"sha", "actor", "workflow", "environment", "run_id", "run_number",
		},
	})
	return b
}

// DSSEEnvelope is a DSSE v1 envelope carrying a signed in-toto payload.
type DSSEEnvelope struct {
	PayloadType string          `json:"payloadType"`
	Payload     string          `json:"payload"`
	Signatures  []DSSESignature `json:"signatures"`
}

// DSSESignature is one DSSE signature entry.
type DSSESignature struct {
	KeyID string `json:"keyid"`
	Sig   string `json:"sig"`
}

// SignDSSE signs payloadType/payload with the issuer key and returns a DSSE
// v1 envelope. The PAE pre-authentication encoding is signed directly (no
// JWT header/payload wrapping), so verifiers only need the public JWKS.
func (i *Issuer) SignDSSE(payloadType string, payload []byte) (DSSEEnvelope, error) {
	if strings.TrimSpace(payloadType) == "" {
		return DSSEEnvelope{}, errors.New("DSSE payload type is required")
	}
	pae := dssePAE(payloadType, payload)
	sig, err := i.signBytes(pae)
	if err != nil {
		return DSSEEnvelope{}, fmt.Errorf("sign DSSE payload: %w", err)
	}
	return DSSEEnvelope{
		PayloadType: payloadType,
		Payload:     base64.StdEncoding.EncodeToString(payload),
		Signatures: []DSSESignature{{
			KeyID: i.kid,
			Sig:   base64.StdEncoding.EncodeToString(sig),
		}},
	}, nil
}

func dssePAE(payloadType string, payload []byte) []byte {
	return []byte(fmt.Sprintf("DSSEv1 %d %s %d %s", len(payloadType), payloadType, len(payload), payload))
}

func (i *Issuer) signBytes(msg []byte) ([]byte, error) {
	digest := sha256.Sum256(msg)
	switch key := i.signer.(type) {
	case *rsa.PrivateKey:
		return rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	case *ecdsa.PrivateKey:
		r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
		if err != nil {
			return nil, err
		}
		return append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...), nil
	default:
		return nil, errors.New("unsupported OIDC signer")
	}
}

// VerifyDSSE verifies env against a JWKS document and returns the decoded
// payload. Only RS256 and ES256 keys are accepted; the signature key must
// match the envelope keyid (when present) and the JWKS entry.
func VerifyDSSE(jwks []byte, env DSSEEnvelope) ([]byte, error) {
	if len(env.Signatures) == 0 {
		return nil, errors.New("DSSE envelope has no signatures")
	}
	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		return nil, fmt.Errorf("decode DSSE payload: %w", err)
	}
	sig, err := base64.StdEncoding.DecodeString(env.Signatures[0].Sig)
	if err != nil {
		return nil, fmt.Errorf("decode DSSE signature: %w", err)
	}
	var doc struct {
		Keys []struct {
			Kty string `json:"kty"`
			Alg string `json:"alg"`
			Kid string `json:"kid"`
			Use string `json:"use"`
			N   string `json:"n"`
			E   string `json:"e"`
			Crv string `json:"crv"`
			X   string `json:"x"`
			Y   string `json:"y"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(jwks, &doc); err != nil {
		return nil, fmt.Errorf("decode JWKS: %w", err)
	}
	pae := dssePAE(env.PayloadType, payload)
	digest := sha256.Sum256(pae)
	wantKid := env.Signatures[0].KeyID
	for _, k := range doc.Keys {
		if wantKid != "" && k.Kid != wantKid {
			continue
		}
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		switch k.Kty {
		case "RSA":
			if k.Alg != "" && k.Alg != "RS256" {
				continue
			}
			nb, err := base64.RawURLEncoding.DecodeString(k.N)
			if err != nil {
				continue
			}
			eb, err := base64.RawURLEncoding.DecodeString(k.E)
			if err != nil {
				continue
			}
			pub := &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: int(new(big.Int).SetBytes(eb).Int64())}
			if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err == nil {
				return payload, nil
			}
		case "EC":
			if k.Crv != "P-256" || (k.Alg != "" && k.Alg != "ES256") {
				continue
			}
			xb, err := base64.RawURLEncoding.DecodeString(k.X)
			if err != nil {
				continue
			}
			yb, err := base64.RawURLEncoding.DecodeString(k.Y)
			if err != nil {
				continue
			}
			if len(sig) != 64 {
				continue
			}
			pub := &ecdsa.PublicKey{
				Curve: elliptic.P256(),
				X:     new(big.Int).SetBytes(xb),
				Y:     new(big.Int).SetBytes(yb),
			}
			if ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
				return payload, nil
			}
		}
	}
	return nil, errors.New("DSSE signature does not verify against the JWKS")
}

// Sign mints a compact JWT for claims. The issuer is always stamped from the
// configured issuer URL.
func (i *Issuer) Sign(claims Claims) (string, error) {
	claims.Iss = i.issuer
	if claims.Sub == "" || claims.Aud == "" {
		return "", errors.New("OIDC token requires sub and aud claims")
	}
	if claims.Iat == 0 || claims.Exp <= claims.Iat {
		return "", errors.New("OIDC token requires a valid iat/exp window")
	}
	header, err := json.Marshal(struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
		Kid string `json:"kid"`
	}{Alg: i.alg, Typ: "JWT", Kid: i.kid})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(header) + "." +
		base64.RawURLEncoding.EncodeToString(payload)
	sig, err := i.signBytes([]byte(signingInput))
	if err != nil {
		return "", fmt.Errorf("sign OIDC token: %w", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}
