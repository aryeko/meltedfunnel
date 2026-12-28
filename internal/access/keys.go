// Package access decides who may use which project: scripts by a key, and the admin by a
// session in the browser.
package access

import (
	"context"
	"crypto/sha256"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// Keys holds all keys in memory, so checking one costs no query.
type Keys struct {
	store     *postgres.Store
	reloading sync.Mutex // so that an older answer never replaces a newer one
	active    atomic.Pointer[postgres.ActiveKeys]
}

// LoadKeys reads the keys.
func LoadKeys(ctx context.Context, store *postgres.Store) (*Keys, error) {
	k := &Keys{store: store}
	return k, k.reload(ctx)
}

// Changed reads the keys again, after one was created or revoked. It does so even if the
// request that changed them is gone, because a revoked key must not live on in memory.
func (k *Keys) Changed(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return k.reload(ctx)
}

func (k *Keys) reload(ctx context.Context) error {
	k.reloading.Lock()
	defer k.reloading.Unlock()
	active, err := k.store.ActiveKeys(ctx)
	if err != nil {
		return err
	}
	k.active.Store(&active)
	return nil
}

// Project returns the project that a key of this kind opens.
func (k *Keys) Project(kind postgres.KeyKind, key string) (id int64, ok bool) {
	id, ok = (*k.active.Load())[kind][sha256.Sum256([]byte(key))]
	return id, ok
}
