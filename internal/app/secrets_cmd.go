package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// rotateBatch is the number of values re-encrypted per round.
const rotateBatch = 100

// listAllLimit bounds the listing behind "secrets status": far more encrypted
// values than any deployment holds (one per connection and endpoint secret).
const listAllLimit = 1 << 20

// boxFromConfig builds the crypto box from crypto.keys and crypto.active_key_id.
func boxFromConfig(cfg *config.Config) (secrets.Box, error) {
	keys := make(map[string]string, len(cfg.Crypto.Keys))
	for id, k := range cfg.Crypto.Keys {
		keys[id] = k.Reveal()
	}
	box, err := secrets.NewBoxFromBase64(cfg.Crypto.ActiveKeyID, keys)
	if err != nil {
		return nil, fmt.Errorf("build crypto box: %w", err)
	}
	return box, nil
}

// secretAAD maps a stored value to the additional authenticated data it was
// sealed with (the service layer seals with the same table and column names).
func secretAAD(ref store.SecretRef) (string, error) {
	switch ref.Kind {
	case store.SecretEndpoint:
		return secrets.SecretAAD("endpoint_secrets", "secret_blob", ref.ID), nil
	case store.SecretConnection:
		return secrets.SecretAAD("connections", "secret_blob", ref.ID), nil
	default:
		return "", fmt.Errorf("unknown secret kind %q", ref.Kind)
	}
}

// SecretsStatus prints how many encrypted values use each key id, so an
// operator knows when a retired key can be removed from the configuration.
func SecretsStatus(ctx context.Context, cfg *config.Config, out io.Writer) error {
	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }() //nolint:contextcheck // Close uses its own bounded context

	refs, err := st.Maintenance().SecretsNotUsingKey(ctx, "", listAllLimit)
	if err != nil {
		return fmt.Errorf("list encrypted values: %w", err)
	}
	counts := map[string]int{}
	for _, id := range sortedKeyIDs(cfg) {
		counts[id] = 0
	}
	for _, ref := range refs {
		counts[ref.Enc.KeyID]++
	}
	ids := make([]string, 0, len(counts))
	for id := range counts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		note := ""
		switch {
		case id == cfg.Crypto.ActiveKeyID:
			note = " (active)"
		case !hasKey(cfg, id):
			note = " (NOT CONFIGURED: startup will refuse to run)"
		case counts[id] == 0:
			note = " (unused, can be removed)"
		}
		_, _ = fmt.Fprintf(out, "key %s: %d values%s\n", id, counts[id], note)
	}
	return nil
}

// SecretsRotate re-encrypts every value that does not use the active key: open
// with its own key, seal with the active one, store, in batches. It is
// idempotent and safe to interrupt. With dryRun it only reports the count.
// With SQLite stop the service first (single-instance database).
func SecretsRotate(ctx context.Context, cfg *config.Config, dryRun bool, out io.Writer) error {
	box, err := boxFromConfig(cfg)
	if err != nil {
		return err
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }() //nolint:contextcheck // Close uses its own bounded context

	active := box.ActiveKeyID()
	if dryRun {
		refs, err := st.Maintenance().SecretsNotUsingKey(ctx, active, listAllLimit)
		if err != nil {
			return fmt.Errorf("list encrypted values: %w", err)
		}
		_, _ = fmt.Fprintf(out, "dry run: %d values would move to key %s\n", len(refs), active)
		return nil
	}

	total := 0
	for {
		refs, err := st.Maintenance().SecretsNotUsingKey(ctx, active, rotateBatch)
		if err != nil {
			return fmt.Errorf("list encrypted values: %w", err)
		}
		if len(refs) == 0 {
			break
		}
		for _, ref := range refs {
			if err := rotateOne(ctx, box, st.Maintenance(), ref); err != nil {
				return err
			}
			total++
		}
	}
	_, _ = fmt.Fprintf(out, "re-encrypted %d values with key %s\n", total, active)
	return nil
}

func rotateOne(ctx context.Context, box secrets.Box, m store.MaintenanceRepo, ref store.SecretRef) error {
	aad, err := secretAAD(ref)
	if err != nil {
		return err
	}
	if !box.HasKey(ref.Enc.KeyID) {
		return fmt.Errorf("%s %s uses key %q which is not configured: add it to crypto.keys first", ref.Kind, ref.ID, ref.Enc.KeyID)
	}
	plain, err := box.Open(ref.Enc.KeyID, ref.Enc.Blob, aad)
	if err != nil {
		return fmt.Errorf("open %s %s: %w", ref.Kind, ref.ID, err)
	}
	keyID, blob, err := box.Seal(plain, aad)
	clear(plain)
	if err != nil {
		return fmt.Errorf("seal %s %s: %w", ref.Kind, ref.ID, err)
	}
	if keyID == ref.Enc.KeyID {
		return errors.New("rotation made no progress: the active key equals the stored key id")
	}
	if err := m.UpdateSecret(ctx, ref, domain.EncryptedSecret{KeyID: keyID, Blob: blob}); err != nil {
		return fmt.Errorf("store %s %s: %w", ref.Kind, ref.ID, err)
	}
	return nil
}

func sortedKeyIDs(cfg *config.Config) []string {
	ids := make([]string, 0, len(cfg.Crypto.Keys))
	for id := range cfg.Crypto.Keys {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func hasKey(cfg *config.Config, id string) bool {
	_, ok := cfg.Crypto.Keys[id]
	return ok
}
