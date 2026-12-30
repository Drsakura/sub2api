package managedbridge

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// Only the account database has the random 256-bit binding key. On disk the
// grant is encrypted and scoped to the exact client, callback and team.
func (a *Accio) vault(key string) (string, cipher.AEAD, []byte, error) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(key)
	if err != nil || len(raw) != 32 || len(key) != 43 {
		return "", nil, nil, errAccio
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return "", nil, nil, err
	}
	gcm, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return "", nil, nil, err
	}
	file := fmt.Sprintf("%x.enc", sha256.Sum256(raw))
	return file, gcm, []byte("accio:v1\x00" + a.clientID + "\x00" + a.callback + "\x00" + a.team), nil
}

func (a *Accio) save(key string, g *accioGrant) error {
	path, box, aad, err := a.vault(key)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(a.dir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(g)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(a.dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	tmp := ".grant-" + randomID()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmp) }()
	// NewGCMWithRandomNonce generates and prepends a fresh nonce internally.
	// Its API requires an empty nonce argument, not an externally supplied IV.
	_, err = f.Write(box.Seal(nil, nil, data, aad)) //nolint:gosec // G407: random nonce is generated inside the standard library.
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return root.Rename(tmp, path)
}

// RemoveAccioGrant removes only the grant addressed by a binding key.
// Share the refresh lock so an in-flight refresh cannot recreate it.
func RemoveAccioGrant(dir, key string) error {
	path, _, _, err := (&Accio{}).vault(key)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	lock := path + ".refresh"
	f, err := root.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_ = f.Close()
	defer func() { _ = root.Remove(lock) }()
	err = root.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (a *Accio) load(ctx context.Context, key string) (*accioGrant, error) {
	path, box, aad, err := a.vault(key)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(a.dir)
	if err != nil {
		return nil, errAccio
	}
	defer func() { _ = root.Close() }()
	// Serialize refresh across the old and new workers during a graceful update.
	// A stale lock after a crash fails closed; never spend a rotating grant twice.
	for {
		encrypted, err := root.ReadFile(path)
		if err != nil {
			return nil, errAccio
		}
		raw, err := box.Open(nil, nil, encrypted, aad)
		if err != nil {
			return nil, errAccio
		}
		var g accioGrant
		if json.Unmarshal(raw, &g) != nil || g.Team != a.team || len(g.Models) == 0 {
			return nil, errAccio
		}
		if g.Expiry > time.Now().Unix()+90 {
			return &g, nil
		}
		lock := path + ".refresh"
		f, err := root.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if os.IsExist(err) {
			info, e := root.Stat(lock)
			if e == nil && time.Since(info.ModTime()) > 30*time.Second {
				return nil, errAccio
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}
		if err != nil {
			return nil, errAccio
		}
		_ = f.Close()
		latest, err := root.ReadFile(path)
		if err != nil || sha256.Sum256(latest) != sha256.Sum256(encrypted) {
			_ = root.Remove(lock)
			if err != nil {
				return nil, errAccio
			}
			continue
		}
		defer func() { _ = root.Remove(lock) }()
		next, err := a.token(context.WithoutCancel(ctx), "/api/auth/refresh_token", map[string]string{"accessToken": g.Access, "refreshToken": g.Refresh})
		if err != nil {
			return nil, errAccio
		}
		next.Models = g.Models
		if err = a.save(key, next); err != nil {
			return nil, errAccio
		}
		return next, nil
	}
}
