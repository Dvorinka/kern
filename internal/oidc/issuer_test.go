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
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeKeyFile(t *testing.T, blockType string, der []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "key.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func testClaims() Claims {
	return Claims{
		Iss:         "must-be-overridden",
		Sub:         "repo:owner/repo:ref:refs/heads/main",
		Aud:         "sts.amazonaws.com",
		Iat:         1700000000,
		Exp:         1700000300,
		Jti:         "token-id",
		Repository:  "owner/repo",
		Ref:         "refs/heads/main",
		Sha:         "deadbeef",
		Actor:       "octocat",
		Workflow:    "CI",
		Environment: "prod",
		RunID:       "11111111-1111-1111-1111-111111111111",
		RunNumber:   7,
	}
}

func decodeJWKS(t *testing.T, issuer *Issuer) map[string]any {
	t.Helper()
	var doc struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.Unmarshal(issuer.JWKS(), &doc); err != nil {
		t.Fatalf("jwks json: %v", err)
	}
	if len(doc.Keys) != 1 {
		t.Fatalf("jwks keys = %d, want 1", len(doc.Keys))
	}
	return doc.Keys[0]
}

func verifyAgainstJWKS(t *testing.T, issuer *Issuer, token string, wantAlg string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d segments, want 3", len(parts))
	}
	headerJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("header decode: %v", err)
	}
	var header map[string]any
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		t.Fatalf("header json: %v", err)
	}
	if header["alg"] != wantAlg || header["typ"] != "JWT" {
		t.Fatalf("header = %v, want alg=%s typ=JWT", header, wantAlg)
	}
	key := decodeJWKS(t, issuer)
	if header["kid"] != key["kid"] || key["alg"] != wantAlg || key["use"] != "sig" {
		t.Fatalf("header kid/JWKS mismatch: header=%v jwk=%v", header, key)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("signature decode: %v", err)
	}
	switch wantAlg {
	case "RS256":
		nb, err := base64.RawURLEncoding.DecodeString(key["n"].(string))
		if err != nil {
			t.Fatal(err)
		}
		eb, err := base64.RawURLEncoding.DecodeString(key["e"].(string))
		if err != nil {
			t.Fatal(err)
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: int(new(big.Int).SetBytes(eb).Int64())}
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
			t.Fatalf("RS256 signature invalid: %v", err)
		}
	case "ES256":
		if key["crv"] != "P-256" {
			t.Fatalf("jwk crv = %v", key["crv"])
		}
		xb, err := base64.RawURLEncoding.DecodeString(key["x"].(string))
		if err != nil {
			t.Fatal(err)
		}
		yb, err := base64.RawURLEncoding.DecodeString(key["y"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if len(sig) != 64 {
			t.Fatalf("ES256 signature length = %d, want 64", len(sig))
		}
		pub := &ecdsa.PublicKey{
			Curve: elliptic.P256(),
			X:     new(big.Int).SetBytes(xb),
			Y:     new(big.Int).SetBytes(yb),
		}
		r := new(big.Int).SetBytes(sig[:32])
		s := new(big.Int).SetBytes(sig[32:])
		if !ecdsa.Verify(pub, digest[:], r, s) {
			t.Fatal("ES256 signature invalid")
		}
	default:
		t.Fatalf("unsupported test alg %q", wantAlg)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("payload decode: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("payload json: %v", err)
	}
	return claims
}

func TestLoadRS256SignsAndServesJWKS(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	path := writeKeyFile(t, "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(key))
	issuer, err := Load(path, "https://ci.example.com/")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if issuer.Issuer() != "https://ci.example.com" || issuer.Alg() != "RS256" {
		t.Fatalf("issuer=%q alg=%q", issuer.Issuer(), issuer.Alg())
	}
	var discovery map[string]any
	if err := json.Unmarshal(issuer.Discovery(), &discovery); err != nil {
		t.Fatalf("discovery json: %v", err)
	}
	if discovery["issuer"] != "https://ci.example.com" ||
		discovery["jwks_uri"] != "https://ci.example.com/.well-known/jwks.json" {
		t.Fatalf("discovery = %v", discovery)
	}
	algs := discovery["id_token_signing_alg_values_supported"].([]any)
	if len(algs) != 1 || algs[0] != "RS256" {
		t.Fatalf("discovery algs = %v", algs)
	}
	token, err := issuer.Sign(testClaims())
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	claims := verifyAgainstJWKS(t, issuer, token, "RS256")
	for k, want := range map[string]any{
		"iss": "https://ci.example.com", "sub": "repo:owner/repo:ref:refs/heads/main",
		"aud": "sts.amazonaws.com", "repository": "owner/repo", "ref": "refs/heads/main",
		"sha": "deadbeef", "actor": "octocat", "workflow": "CI", "environment": "prod",
		"run_id": "11111111-1111-1111-1111-111111111111", "run_number": float64(7),
		"jti": "token-id",
	} {
		if claims[k] != want {
			t.Errorf("claim %s = %v, want %v", k, claims[k], want)
		}
	}
	if claims["iat"] != float64(1700000000) || claims["exp"] != float64(1700000300) {
		t.Errorf("iat/exp = %v/%v", claims["iat"], claims["exp"])
	}
}

func TestLoadES256SignsAndServesJWKS(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	path := writeKeyFile(t, "EC PRIVATE KEY", der)
	issuer, err := Load(path, "https://ci.example.com")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if issuer.Alg() != "ES256" {
		t.Fatalf("alg = %q, want ES256", issuer.Alg())
	}
	var discovery map[string]any
	if err := json.Unmarshal(issuer.Discovery(), &discovery); err != nil {
		t.Fatal(err)
	}
	algs := discovery["id_token_signing_alg_values_supported"].([]any)
	if len(algs) != 1 || algs[0] != "ES256" {
		t.Fatalf("discovery algs = %v", algs)
	}
	token, err := issuer.Sign(testClaims())
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	claims := verifyAgainstJWKS(t, issuer, token, "ES256")
	if claims["aud"] != "sts.amazonaws.com" {
		t.Fatalf("aud = %v", claims["aud"])
	}
}

func TestLoadPKCS8Keys(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaDER, err := x509.MarshalPKCS8PrivateKey(rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(writeKeyFile(t, "PRIVATE KEY", rsaDER), "https://ci.example.com"); err != nil {
		t.Fatalf("PKCS8 RSA: %v", err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, err := x509.MarshalPKCS8PrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(writeKeyFile(t, "PRIVATE KEY", ecDER), "https://ci.example.com"); err != nil {
		t.Fatalf("PKCS8 EC: %v", err)
	}
}

func TestLoadRejectsUnsupportedAndMissingKeys(t *testing.T) {
	if _, err := Load("", "https://ci.example.com"); err == nil {
		t.Fatal("empty key file accepted")
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing.pem"), "https://ci.example.com"); err == nil {
		t.Fatal("missing key file accepted")
	}
	if _, err := Load(writeKeyFile(t, "PRIVATE KEY", []byte("not a key")), "https://ci.example.com"); err == nil {
		t.Fatal("invalid PEM accepted")
	}
	smallRSA, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(writeKeyFile(t, "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(smallRSA)), "https://ci.example.com"); err == nil {
		t.Fatal("1024-bit RSA key accepted")
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p384DER, err := x509.MarshalECPrivateKey(p384)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(writeKeyFile(t, "EC PRIVATE KEY", p384DER), "https://ci.example.com"); err == nil {
		t.Fatal("P-384 EC key accepted")
	}
}

func TestSignAndVerifyDSSE(t *testing.T) {
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[{"name":"dist/app.tar.gz","digest":{"sha256":"abc"}}]}`)
	for name, key := range map[string]crypto.Signer{"ES256": ecKey, "RS256": rsaKey} {
		t.Run(name, func(t *testing.T) {
			issuer, err := New("https://ci.example.com", key)
			if err != nil {
				t.Fatal(err)
			}
			env, err := issuer.SignDSSE("application/vnd.in-toto+json", payload)
			if err != nil {
				t.Fatalf("SignDSSE: %v", err)
			}
			if env.PayloadType != "application/vnd.in-toto+json" || len(env.Signatures) != 1 ||
				env.Signatures[0].KeyID != issuer.KeyID() {
				t.Fatalf("envelope = %+v", env)
			}
			got, err := VerifyDSSE(issuer.JWKS(), env)
			if err != nil {
				t.Fatalf("VerifyDSSE: %v", err)
			}
			if string(got) != string(payload) {
				t.Fatalf("payload = %s, want %s", got, payload)
			}
			// Tampered payload and signature must fail.
			bad := env
			bad.Payload = base64.StdEncoding.EncodeToString([]byte(`{"tampered":true}`))
			if _, err := VerifyDSSE(issuer.JWKS(), bad); err == nil {
				t.Fatal("tampered payload verified")
			}
			bad = env
			bad.Signatures = append([]DSSESignature(nil), env.Signatures...)
			sig, _ := base64.StdEncoding.DecodeString(bad.Signatures[0].Sig)
			sig[0] ^= 0xff
			bad.Signatures[0].Sig = base64.StdEncoding.EncodeToString(sig)
			if _, err := VerifyDSSE(issuer.JWKS(), bad); err == nil {
				t.Fatal("tampered signature verified")
			}
			// A different issuer key must not verify.
			otherKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			other, _ := New("https://ci.example.com", otherKey)
			if _, err := VerifyDSSE(other.JWKS(), env); err == nil {
				t.Fatal("foreign JWKS verified")
			}
		})
	}
}

func TestSignDSSEValidation(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := New("https://ci.example.com", key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := issuer.SignDSSE("", []byte("x")); err == nil {
		t.Fatal("empty payload type accepted")
	}
	if _, err := VerifyDSSE(issuer.JWKS(), DSSEEnvelope{}); err == nil {
		t.Fatal("empty envelope verified")
	}
}

func TestSignValidation(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New("", key); err == nil {
		t.Fatal("empty issuer URL accepted")
	}
	issuer, err := New("https://ci.example.com", key)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Claims){
		"missing sub": func(c *Claims) { c.Sub = "" },
		"missing aud": func(c *Claims) { c.Aud = "" },
		"bad window":  func(c *Claims) { c.Exp = c.Iat },
	} {
		claims := testClaims()
		mutate(&claims)
		if _, err := issuer.Sign(claims); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
