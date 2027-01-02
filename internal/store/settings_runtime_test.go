package store

import (
	"errors"
	"testing"

	"github.com/dvorinka/kern/internal/secrets"
)

func TestInstanceSettingsCRUDConflictAndRekey(t *testing.T) {
	s, ctx := testStore(t)
	t.Cleanup(func() {
		_, _ = s.Pool().Exec(ctx, `DELETE FROM instance_settings WHERE key IN ('default_image', 'github_token')`)
	})

	// Non-secret insert with expectedRevision=0.
	zero := int64(0)
	st, err := s.UpsertInstanceSetting(ctx, "default_image", "ubuntu:24.04", nil, nil, false, "api", nil, &zero)
	if err != nil || st.Revision != 1 || st.Value != "ubuntu:24.04" {
		t.Fatalf("insert default_image = %+v err=%v", st, err)
	}
	// Duplicate create with expectedRevision=0 returns ErrConflict.
	if _, err := s.UpsertInstanceSetting(ctx, "default_image", "other", nil, nil, false, "api", nil, &zero); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate create, got %v", err)
	}
	// Matching revision advances to 2; stale revision fails.
	one := int64(1)
	st2, err := s.UpsertInstanceSetting(ctx, "default_image", "ghcr.io/example/ci:1", nil, nil, false, "cli", nil, &one)
	if err != nil || st2.Revision != 2 || st2.Value != "ghcr.io/example/ci:1" {
		t.Fatalf("update default_image = %+v err=%v", st2, err)
	}
	if _, err := s.UpsertInstanceSetting(ctx, "default_image", "stale", nil, nil, false, "api", nil, &one); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on stale revision, got %v", err)
	}

	// Secret row stores ciphertext/nonce only, never plaintext value.
	oldKey := []byte("11111111111111111111111111111111")
	newKey := []byte("22222222222222222222222222222222")
	oldCipher, _ := secrets.New(oldKey)
	rotCipher, _ := secrets.NewWithFallback(newKey, oldKey)
	newOnly, _ := secrets.New(newKey)

	aad := "instance_setting|github_token"
	ct, nonce, err := oldCipher.EncryptAAD("ghp_secret_value", aad)
	if err != nil {
		t.Fatal(err)
	}
	secRow, err := s.UpsertInstanceSetting(ctx, "github_token", "must-be-cleared", ct, nonce, true, "api", nil, nil)
	if err != nil {
		t.Fatalf("upsert secret: %v", err)
	}
	if secRow.Value != "" || !secRow.IsSecret {
		t.Fatalf("secret row leaked value: %+v", secRow)
	}

	// Rekey dry-run detects 1 secret, live re-seals under newKey.
	checked, rekeyed, err := s.RekeyInstanceSettings(ctx, rotCipher, true)
	if err != nil || checked != 1 || rekeyed != 1 {
		t.Fatalf("dry-run rekey = checked:%d rekeyed:%d err:%v", checked, rekeyed, err)
	}
	checked, rekeyed, err = s.RekeyInstanceSettings(ctx, rotCipher, false)
	if err != nil || checked != 1 || rekeyed != 1 {
		t.Fatalf("live rekey = checked:%d rekeyed:%d err:%v", checked, rekeyed, err)
	}
	loaded, err := s.GetInstanceSetting(ctx, "github_token")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := newOnly.DecryptAAD(loaded.Ciphertext, loaded.Nonce, aad); err != nil || got != "ghp_secret_value" {
		t.Fatalf("newOnly decrypt = %q err=%v", got, err)
	}

	// Delete removes the row; second delete returns ErrNotFound.
	if err := s.DeleteInstanceSetting(ctx, "default_image"); err != nil {
		t.Fatalf("delete default_image: %v", err)
	}
	if err := s.DeleteInstanceSetting(ctx, "default_image"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete err = %v, want ErrNotFound", err)
	}
}
