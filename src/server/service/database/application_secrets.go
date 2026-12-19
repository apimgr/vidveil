// SPDX-License-Identifier: MIT
package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/apimgr/vidveil/src/common/dbstore"
)

// ReadApplicationSecrets returns the application secret snapshot with mirrored
// encrypted values decrypted before they leave the database layer.
func (d *AppDatabase) ReadApplicationSecrets(ctx context.Context) (map[string]string, error) {
	secrets := make(map[string]string)
	const query = "SELECT name, value FROM app_secrets ORDER BY name"
	err := d.Read(ctx, func(readCtx context.Context, reader dbstore.Reader) error {
		rows, err := reader.QueryContext(readCtx, query)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var key, value string
			if err := rows.Scan(&key, &value); err != nil {
				return err
			}
			if d.cache != nil && strings.HasPrefix(value, "enc:v1:") {
				if err := d.cache.decryptSecretValues(query, []any{&value}); err != nil {
					return err
				}
			}
			secrets[key] = value
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("read application secrets: %w", err)
	}
	return secrets, nil
}
