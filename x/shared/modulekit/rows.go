// Package modulekit holds the small store and block-step helpers the economic
// modules (emission, stakebook, timelock, custody) share.
package modulekit

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"
)

// ImportRows writes genesis rows under the key derived from each row and
// refuses two rows with the same key.
func ImportRows[K, V any](ctx context.Context, name string, rows collections.Map[K, V], values []V, key func(V) K) error {
	for i, value := range values {
		k := key(value)
		exists, err := rows.Has(ctx, k)
		if err != nil {
			return fmt.Errorf("%s[%d]: %w", name, i, err)
		}
		if exists {
			return fmt.Errorf("%s[%d]: duplicate key", name, i)
		}
		if err := rows.Set(ctx, k, value); err != nil {
			return fmt.Errorf("%s[%d]: %w", name, i, err)
		}
	}
	return nil
}

// ExportRows returns every row in key order.
func ExportRows[K, V any](ctx context.Context, name string, rows collections.Map[K, V]) ([]V, error) {
	values := []V{}
	if err := rows.Walk(ctx, nil, func(_ K, value V) (bool, error) {
		values = append(values, value)
		return false, nil
	}); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return values, nil
}
