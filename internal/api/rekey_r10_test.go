package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/secrets"
	"github.com/dvorinka/kern/internal/store"
)

func TestHMACDomainSeparationAndLegacyFallback(t *testing.T) {
	oldSecret := "old-session-secret-0123456789abcdef"
	newSecret := "new-session-secret-fedcba9876543210"
	s := &Server{Cfg: &config.Config{SessionSecret: newSecret, SessionSecretPrevious: oldSecret}}
	jobID := uuid.New()

	// New tokens use HKDF-derived keys and round-trip cleanly.
	jwtTok := s.cacheJobToken(jobID)
	if got, ok := s.parseCacheJobToken(jwtTok); !ok || got != jobID {
		t.Fatalf("cacheJobToken round-trip failed: %s %v", got, ok)
	}
	dlTok := s.signCacheRef("cache/proj/key")
	if got, ok := s.verifyCacheRef(dlTok); !ok || got != "cache/proj/key" {
		t.Fatalf("signCacheRef round-trip failed: %q %v", got, ok)
	}
	oidcTok := s.oidcRequestToken(jobID, 600)
	if got, ok := s.parseOIDCRequestToken(oidcTok); !ok || got != jobID {
		t.Fatalf("oidcRequestToken round-trip failed: %s %v", got, ok)
	}

	// Legacy raw-key HMAC signed with previous session secret stays accepted.
	exp := time.Now().Add(time.Hour).Unix()
	refB64 := base64.RawURLEncoding.EncodeToString([]byte("cache/legacy"))
	mac := hmac.New(sha256.New, []byte(oldSecret))
	_, _ = fmt.Fprintf(mac, "v1|%d|cache/legacy", exp)
	legacyDL := fmt.Sprintf("%d.%s.%s", exp, refB64, base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
	if got, ok := s.verifyCacheRef(legacyDL); !ok || got != "cache/legacy" {
		t.Fatalf("legacy previous-key cache ref failed: %q %v", got, ok)
	}

	// Wrong domain key fails verification.
	badSig := s.hmacSign(hmacDomainGHCacheDL, []byte(fmt.Sprintf("oidc|v1|%s|%d", jobID, exp)))
	badOIDC := fmt.Sprintf("%s.%s.%d.%s", oidcRequestPfx, jobID, exp, base64.RawURLEncoding.EncodeToString(badSig))
	if _, ok := s.parseOIDCRequestToken(badOIDC); ok {
		t.Fatal("cross-domain HMAC token must be rejected")
	}
}

func TestSystemRekeyDryRunAndLive(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, token := bootstrapHAUser(t, ctx, st, "rekey", "rekey-pass-123456")

	oldKey := []byte("11111111111111111111111111111111")
	newKey := []byte("22222222222222222222222222222222")
	oldCipher, err := secrets.New(oldKey)
	if err != nil {
		t.Fatal(err)
	}
	rotCipher, err := secrets.NewWithFallback(newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	newOnly, err := secrets.New(newKey)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Org secret sealed with old key.
	secAAD := fmt.Sprintf("secret|%s|-|-|API_KEY", user.OrgID)
	secCT, secN, err := oldCipher.EncryptAAD("super-secret-value", secAAD)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertSecret(ctx, user.OrgID, nil, nil, "API_KEY", secCT, secN); err != nil {
		t.Fatal(err)
	}

	// 2. Org encrypted setting sealed with old key.
	nsCT, nsN, err := oldCipher.EncryptAAD("notify-secret-plain", "notify_secret|"+user.OrgID.String())
	if err != nil {
		t.Fatal(err)
	}
	encNS := "enc1:" + base64.StdEncoding.EncodeToString(nsCT) + ":" + base64.StdEncoding.EncodeToString(nsN)
	if err := st.PutOrgSetting(ctx, user.OrgID, "notify_secret", encNS); err != nil {
		t.Fatal(err)
	}

	// 3. Project encrypted setting sealed with old key.
	proj, err := st.CreateProject(ctx, user.OrgID, "rekey-"+uuid.NewString()[:8], "Rekey", "", "acme/rekey", "", "main")
	if err != nil {
		t.Fatal(err)
	}
	psCT, psN, err := oldCipher.EncryptAAD("proj-hook-plain", "agent_webhook_secret|project|"+proj.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	encPS := "enc1:" + base64.StdEncoding.EncodeToString(psCT) + ":" + base64.StdEncoding.EncodeToString(psN)
	if err := st.PutProjectSetting(ctx, proj.ID, "agent_webhook_secret", encPS); err != nil {
		t.Fatal(err)
	}

	// 4. GitHub App row sealed with old key.
	appSlug := "rekey-app-" + uuid.NewString()[:6]
	appAAD := fmt.Sprintf("ghapp|%s|%s", user.OrgID, appSlug)
	pemCT, pemN, _ := oldCipher.EncryptAAD("pem-plain", appAAD)
	whCT, whN, _ := oldCipher.EncryptAAD("wh-plain", appAAD)
	if _, err := st.PutGitHubApp(ctx, store.GitHubApp{
		OrgID: user.OrgID, AppID: 424242, Slug: appSlug, Name: "Rekey App",
		PEMCiphertext: pemCT, PEMNonce: pemN, SecretCiphertext: whCT, SecretNonce: whN,
		CreatedBy: user.ID,
	}); err != nil {
		t.Fatal(err)
	}

	srv, router := newHATestServer(t, st, nil, nil, nil, nil)
	srv.Cipher = rotCipher

	// Dry run reports all 4 items without mutating.
	w := haRequest(router, http.MethodPost, "/api/v1/system/rekey", token, []byte(`{"dry_run":true}`))
	if w.Code != http.StatusOK {
		t.Fatalf("dry-run rekey status=%d body=%s", w.Code, w.Body.String())
	}
	var dry store.RekeyResult
	if err := json.Unmarshal(w.Body.Bytes(), &dry); err != nil {
		t.Fatal(err)
	}
	if dry.TotalRekeyed != 4 || !dry.DryRun {
		t.Fatalf("dry-run result = %+v, want total=4", dry)
	}

	// Live rekey re-seals all 4 under newKey.
	w = haRequest(router, http.MethodPost, "/api/v1/system/rekey", token, []byte(`{"dry_run":false}`))
	if w.Code != http.StatusOK {
		t.Fatalf("live rekey status=%d body=%s", w.Code, w.Body.String())
	}
	var live store.RekeyResult
	if err := json.Unmarshal(w.Body.Bytes(), &live); err != nil {
		t.Fatal(err)
	}
	if live.TotalRekeyed != 4 || live.DryRun {
		t.Fatalf("live result = %+v, want total=4", live)
	}
	if strings.Contains(w.Body.String(), "super-secret-value") || strings.Contains(w.Body.String(), "pem-plain") {
		t.Fatal("rekey response leaked plaintext secret")
	}

	// Second run finds zero items needing rekey.
	w = haRequest(router, http.MethodPost, "/api/v1/system/rekey", token, []byte(`{"dry_run":true}`))
	var after store.RekeyResult
	_ = json.Unmarshal(w.Body.Bytes(), &after)
	if after.TotalRekeyed != 0 {
		t.Fatalf("expected 0 needing rekey after rotation, got %+v", after)
	}

	// Verify decrypting with newOnly (no fallback) succeeds for every row.
	secs, err := st.Secrets(ctx, user.OrgID, nil, nil)
	if err != nil || len(secs) != 1 {
		t.Fatalf("secrets = %v len=%d", err, len(secs))
	}
	if newOnly.NeedsRekey(secs[0].Ciphertext, secs[0].Nonce, secAAD) {
		t.Fatal("secret still needs rekey under newOnly")
	}
	if got, err := newOnly.DecryptAAD(secs[0].Ciphertext, secs[0].Nonce, secAAD); err != nil || got != "super-secret-value" {
		t.Fatalf("secret decrypt = %q %v", got, err)
	}
	srv.Cipher = newOnly
	orgRaw, _ := st.OrgSettings(ctx, user.OrgID)
	if got := srv.decryptSettingValue(settingsValue(orgRaw, "notify_secret", ""), "notify_secret|"+user.OrgID.String()); got != "notify-secret-plain" {
		t.Fatalf("org setting decrypt = %q", got)
	}
	projRaw, _ := st.ProjectSettings(ctx, proj.ID)
	if got := srv.decryptSettingValue(settingsValue(projRaw, "agent_webhook_secret", ""), "agent_webhook_secret|project|"+proj.ID.String()); got != "proj-hook-plain" {
		t.Fatalf("project setting decrypt = %q", got)
	}
	apps, err := st.GitHubApps(ctx, user.OrgID)
	if err != nil || len(apps) != 1 {
		t.Fatalf("github apps = %v len=%d", err, len(apps))
	}
	if got, err := newOnly.DecryptAAD(apps[0].PEMCiphertext, apps[0].PEMNonce, appAAD); err != nil || got != "pem-plain" {
		t.Fatalf("app pem decrypt = %q %v", got, err)
	}
}
