package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dvorinka/kern/internal/secrets"
)

// InstanceSetting is one persisted runtime override from instance_settings.
// Secret rows keep value empty and store AES-256-GCM ciphertext/nonce bound to
// AAD "instance_setting|<key>".
type InstanceSetting struct {
	Key        string     `json:"key"`
	Value      string     `json:"value"`
	Ciphertext []byte     `json:"-"`
	Nonce      []byte     `json:"-"`
	IsSecret   bool       `json:"is_secret"`
	Revision   int64      `json:"revision"`
	Source     string     `json:"source"`
	UpdatedBy  *uuid.UUID `json:"updated_by,omitempty"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

const instanceSettingCols = `key, value, ciphertext, nonce, is_secret, revision, source, updated_by, updated_at`

func scanInstanceSetting(row pgx.Row) (InstanceSetting, error) {
	var st InstanceSetting
	err := row.Scan(&st.Key, &st.Value, &st.Ciphertext, &st.Nonce, &st.IsSecret,
		&st.Revision, &st.Source, &st.UpdatedBy, &st.UpdatedAt)
	return st, err
}

func (s *Store) ListInstanceSettings(ctx context.Context) ([]InstanceSetting, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+instanceSettingCols+` FROM instance_settings ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InstanceSetting{}
	for rows.Next() {
		st, err := scanInstanceSetting(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

func (s *Store) GetInstanceSetting(ctx context.Context, key string) (InstanceSetting, error) {
	st, err := scanInstanceSetting(s.pool.QueryRow(ctx, `
		SELECT `+instanceSettingCols+` FROM instance_settings WHERE key = $1`, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return InstanceSetting{}, ErrNotFound
	}
	return st, err
}

// UpsertInstanceSetting persists a runtime override. When expectedRevision is
// non-nil, 0 requires creation (no existing row) and >0 requires an exact
// matching revision, returning ErrConflict otherwise.
func (s *Store) UpsertInstanceSetting(ctx context.Context, key, value string, ct, nonce []byte, isSecret bool, source string, updatedBy *uuid.UUID, expectedRevision *int64) (InstanceSetting, error) {
	if isSecret {
		value = ""
	} else {
		ct, nonce = nil, nil
	}
	if source == "" {
		source = "api"
	}
	if expectedRevision != nil {
		if *expectedRevision == 0 {
			st, err := scanInstanceSetting(s.pool.QueryRow(ctx, `
				INSERT INTO instance_settings (key, value, ciphertext, nonce, is_secret, revision, source, updated_by, updated_at)
				VALUES ($1, $2, $3, $4, $5, 1, $6, $7, now())
				ON CONFLICT (key) DO NOTHING
				RETURNING `+instanceSettingCols,
				key, value, ct, nonce, isSecret, source, updatedBy))
			if errors.Is(err, pgx.ErrNoRows) {
				return InstanceSetting{}, ErrConflict
			}
			return st, err
		}
		st, err := scanInstanceSetting(s.pool.QueryRow(ctx, `
			UPDATE instance_settings
			SET value = $2, ciphertext = $3, nonce = $4, is_secret = $5,
			    revision = revision + 1, source = $6, updated_by = $7, updated_at = now()
			WHERE key = $1 AND revision = $8
			RETURNING `+instanceSettingCols,
			key, value, ct, nonce, isSecret, source, updatedBy, *expectedRevision))
		if errors.Is(err, pgx.ErrNoRows) {
			return InstanceSetting{}, ErrConflict
		}
		return st, err
	}
	return scanInstanceSetting(s.pool.QueryRow(ctx, `
		INSERT INTO instance_settings (key, value, ciphertext, nonce, is_secret, revision, source, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, 1, $6, $7, now())
		ON CONFLICT (key) DO UPDATE SET
			value = EXCLUDED.value,
			ciphertext = EXCLUDED.ciphertext,
			nonce = EXCLUDED.nonce,
			is_secret = EXCLUDED.is_secret,
			revision = instance_settings.revision + 1,
			source = EXCLUDED.source,
			updated_by = EXCLUDED.updated_by,
			updated_at = now()
		RETURNING `+instanceSettingCols,
		key, value, ct, nonce, isSecret, source, updatedBy))
}

func (s *Store) DeleteInstanceSetting(ctx context.Context, key string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM instance_settings WHERE key = $1`, key)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RekeyInstanceSettings re-encrypts secret rows in instance_settings that fail
// strict primary+AAD decryption.
func (s *Store) RekeyInstanceSettings(ctx context.Context, cipher *secrets.Cipher, dryRun bool) (checked, rekeyed int, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		SELECT key, ciphertext, nonce FROM instance_settings
		WHERE is_secret = true AND ciphertext IS NOT NULL AND nonce IS NOT NULL
		FOR UPDATE`)
	if err != nil {
		return 0, 0, err
	}
	type item struct {
		key   string
		ct    []byte
		nonce []byte
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.key, &it.ct, &it.nonce); err != nil {
			rows.Close()
			return 0, 0, err
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	for _, it := range items {
		checked++
		aad := "instance_setting|" + it.key
		if !cipher.NeedsRekey(it.ct, it.nonce, aad) {
			continue
		}
		plain, err := cipher.DecryptAAD(it.ct, it.nonce, aad)
		if err != nil {
			return checked, rekeyed, fmt.Errorf("rekey instance setting %s: %w", it.key, err)
		}
		rekeyed++
		if dryRun {
			continue
		}
		newCT, newNonce, err := cipher.EncryptAAD(plain, aad)
		if err != nil {
			return checked, rekeyed, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE instance_settings SET ciphertext = $2, nonce = $3, updated_at = now()
			WHERE key = $1`, it.key, newCT, newNonce); err != nil {
			return checked, rekeyed, err
		}
	}
	if !dryRun {
		if err := tx.Commit(ctx); err != nil {
			return checked, rekeyed, err
		}
	}
	return checked, rekeyed, nil
}
