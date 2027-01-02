package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/secrets"
)

// RekeyResult reports how many encrypted records in an org were inspected and
// re-sealed under the primary master key with strict AAD binding.
type RekeyResult struct {
	DryRun                 bool `json:"dry_run"`
	SecretsChecked         int  `json:"secrets_checked"`
	SecretsRekeyed         int  `json:"secrets_rekeyed"`
	OrgSettingsChecked     int  `json:"org_settings_checked"`
	OrgSettingsRekeyed     int  `json:"org_settings_rekeyed"`
	ProjectSettingsChecked int  `json:"project_settings_checked"`
	ProjectSettingsRekeyed int  `json:"project_settings_rekeyed"`
	GitHubAppsChecked      int  `json:"github_apps_checked"`
	GitHubAppsRekeyed      int  `json:"github_apps_rekeyed"`
	TotalRekeyed           int  `json:"total_rekeyed"`
}

func uuidPtrStr(id *uuid.UUID) string {
	if id == nil {
		return "-"
	}
	return id.String()
}

func decodeEnc1(raw string) (ct, nonce []byte, ok bool) {
	v := strings.TrimSpace(raw)
	if !strings.HasPrefix(v, "enc1:") {
		return nil, nil, false
	}
	parts := strings.SplitN(v, ":", 3)
	if len(parts) != 3 {
		return nil, nil, false
	}
	c, err1 := base64.StdEncoding.DecodeString(parts[1])
	n, err2 := base64.StdEncoding.DecodeString(parts[2])
	if err1 != nil || err2 != nil {
		return nil, nil, false
	}
	return c, n, true
}

func encodeEnc1(ct, nonce []byte) string {
	return "enc1:" + base64.StdEncoding.EncodeToString(ct) + ":" + base64.StdEncoding.EncodeToString(nonce)
}

// RekeyOrg re-encrypts org-scoped secrets, encrypted org/project settings, and
// GitHub App credentials that cannot decrypt with the primary key and strict
// AAD binding. Dry-run executes all checks inside a rolled-back transaction.
func (s *Store) RekeyOrg(ctx context.Context, orgID uuid.UUID, cipher *secrets.Cipher, dryRun bool) (RekeyResult, error) {
	res := RekeyResult{DryRun: dryRun}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer tx.Rollback(ctx)

	// 1. Secrets table.
	type secRow struct {
		id         uuid.UUID
		projectID  *uuid.UUID
		envID      *uuid.UUID
		name       string
		ciphertext []byte
		nonce      []byte
	}
	sRows, err := tx.Query(ctx, `
		SELECT id, project_id, environment_id, name, ciphertext, nonce
		FROM secrets WHERE org_id = $1 FOR UPDATE`, orgID)
	if err != nil {
		return res, err
	}
	var secs []secRow
	for sRows.Next() {
		var r secRow
		if err := sRows.Scan(&r.id, &r.projectID, &r.envID, &r.name, &r.ciphertext, &r.nonce); err != nil {
			sRows.Close()
			return res, err
		}
		secs = append(secs, r)
	}
	sRows.Close()
	if err := sRows.Err(); err != nil {
		return res, err
	}
	for _, r := range secs {
		res.SecretsChecked++
		aad := fmt.Sprintf("secret|%s|%s|%s|%s", orgID, uuidPtrStr(r.projectID), uuidPtrStr(r.envID), r.name)
		if !cipher.NeedsRekey(r.ciphertext, r.nonce, aad) {
			continue
		}
		plain, err := cipher.DecryptAAD(r.ciphertext, r.nonce, aad)
		if err != nil {
			return res, fmt.Errorf("rekey secret %s: %w", r.name, err)
		}
		res.SecretsRekeyed++
		if dryRun {
			continue
		}
		ct, nonce, err := cipher.EncryptAAD(plain, aad)
		if err != nil {
			return res, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE secrets SET ciphertext = $2, nonce = $3, updated_at = now()
			WHERE id = $1 AND org_id = $4`, r.id, ct, nonce, orgID); err != nil {
			return res, err
		}
	}

	// 2. Org settings (notify_secret, agent_webhook_secret).
	var orgSettingsRaw []byte
	if err := tx.QueryRow(ctx, `SELECT settings FROM orgs WHERE id = $1 FOR UPDATE`, orgID).Scan(&orgSettingsRaw); err != nil {
		return res, err
	}
	orgSettings := map[string]string{}
	if len(orgSettingsRaw) > 0 {
		_ = json.Unmarshal(orgSettingsRaw, &orgSettings)
	}
	orgChanged := false
	for _, k := range []string{"notify_secret", "agent_webhook_secret"} {
		raw, ok := orgSettings[k]
		if !ok || strings.TrimSpace(raw) == "" {
			continue
		}
		res.OrgSettingsChecked++
		aad := k + "|" + orgID.String()
		ct, nonce, isEnc := decodeEnc1(raw)
		if isEnc && !cipher.NeedsRekey(ct, nonce, aad) {
			continue
		}
		plain := raw
		if isEnc {
			plain, err = cipher.DecryptAAD(ct, nonce, aad)
			if err != nil {
				return res, fmt.Errorf("rekey org setting %s: %w", k, err)
			}
		}
		res.OrgSettingsRekeyed++
		if dryRun {
			continue
		}
		newCT, newNonce, err := cipher.EncryptAAD(plain, aad)
		if err != nil {
			return res, err
		}
		orgSettings[k] = encodeEnc1(newCT, newNonce)
		orgChanged = true
	}
	if orgChanged && !dryRun {
		b, err := json.Marshal(orgSettings)
		if err != nil {
			return res, err
		}
		if _, err := tx.Exec(ctx, `UPDATE orgs SET settings = $2 WHERE id = $1`, orgID, b); err != nil {
			return res, err
		}
	}

	// 3. Project settings (agent_webhook_secret).
	type projRow struct {
		id       uuid.UUID
		slug     string
		settings []byte
	}
	pRows, err := tx.Query(ctx, `SELECT id, slug, settings FROM projects WHERE org_id = $1 FOR UPDATE`, orgID)
	if err != nil {
		return res, err
	}
	var projs []projRow
	for pRows.Next() {
		var r projRow
		if err := pRows.Scan(&r.id, &r.slug, &r.settings); err != nil {
			pRows.Close()
			return res, err
		}
		projs = append(projs, r)
	}
	pRows.Close()
	if err := pRows.Err(); err != nil {
		return res, err
	}
	for _, p := range projs {
		pm := map[string]string{}
		if len(p.settings) > 0 {
			_ = json.Unmarshal(p.settings, &pm)
		}
		raw, ok := pm["agent_webhook_secret"]
		if !ok || strings.TrimSpace(raw) == "" {
			continue
		}
		res.ProjectSettingsChecked++
		aad := "agent_webhook_secret|project|" + p.id.String()
		ct, nonce, isEnc := decodeEnc1(raw)
		if isEnc && !cipher.NeedsRekey(ct, nonce, aad) {
			continue
		}
		plain := raw
		if isEnc {
			plain, err = cipher.DecryptAAD(ct, nonce, aad)
			if err != nil {
				return res, fmt.Errorf("rekey project setting %s: %w", p.slug, err)
			}
		}
		res.ProjectSettingsRekeyed++
		if dryRun {
			continue
		}
		newCT, newNonce, err := cipher.EncryptAAD(plain, aad)
		if err != nil {
			return res, err
		}
		pm["agent_webhook_secret"] = encodeEnc1(newCT, newNonce)
		b, err := json.Marshal(pm)
		if err != nil {
			return res, err
		}
		if _, err := tx.Exec(ctx, `UPDATE projects SET settings = $2 WHERE id = $1 AND org_id = $3`, p.id, b, orgID); err != nil {
			return res, err
		}
	}

	// 4. GitHub App credentials.
	type appRow struct {
		id         uuid.UUID
		slug       string
		pemCT      []byte
		pemNonce   []byte
		secCT      []byte
		secNonce   []byte
	}
	aRows, err := tx.Query(ctx, `
		SELECT id, slug, pem_ciphertext, pem_nonce, secret_ciphertext, secret_nonce
		FROM github_apps WHERE org_id = $1 FOR UPDATE`, orgID)
	if err != nil {
		return res, err
	}
	var apps []appRow
	for aRows.Next() {
		var r appRow
		if err := aRows.Scan(&r.id, &r.slug, &r.pemCT, &r.pemNonce, &r.secCT, &r.secNonce); err != nil {
			aRows.Close()
			return res, err
		}
		apps = append(apps, r)
	}
	aRows.Close()
	if err := aRows.Err(); err != nil {
		return res, err
	}
	for _, a := range apps {
		res.GitHubAppsChecked++
		aad := fmt.Sprintf("ghapp|%s|%s", orgID, a.slug)
		needPEM := cipher.NeedsRekey(a.pemCT, a.pemNonce, aad)
		needSec := cipher.NeedsRekey(a.secCT, a.secNonce, aad)
		if !needPEM && !needSec {
			continue
		}
		res.GitHubAppsRekeyed++
		if needPEM {
			plain, err := cipher.DecryptAAD(a.pemCT, a.pemNonce, aad)
			if err != nil {
				return res, fmt.Errorf("rekey github app %s pem: %w", a.slug, err)
			}
			if !dryRun {
				a.pemCT, a.pemNonce, err = cipher.EncryptAAD(plain, aad)
				if err != nil {
					return res, err
				}
			}
		}
		if needSec {
			plain, err := cipher.DecryptAAD(a.secCT, a.secNonce, aad)
			if err != nil {
				return res, fmt.Errorf("rekey github app %s webhook secret: %w", a.slug, err)
			}
			if !dryRun {
				a.secCT, a.secNonce, err = cipher.EncryptAAD(plain, aad)
				if err != nil {
					return res, err
				}
			}
		}
		if !dryRun {
			if _, err := tx.Exec(ctx, `
				UPDATE github_apps
				SET pem_ciphertext = $2, pem_nonce = $3, secret_ciphertext = $4, secret_nonce = $5
				WHERE id = $1 AND org_id = $6`,
				a.id, a.pemCT, a.pemNonce, a.secCT, a.secNonce, orgID); err != nil {
				return res, err
			}
		}
	}

	res.TotalRekeyed = res.SecretsRekeyed + res.OrgSettingsRekeyed + res.ProjectSettingsRekeyed + res.GitHubAppsRekeyed
	if !dryRun {
		if err := tx.Commit(ctx); err != nil {
			return res, err
		}
	}
	return res, nil
}
