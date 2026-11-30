package auth

import (
	"bytes"
	"fmt"

	"github.com/anclavehq/hangar/internal/database"
)

var legacyTokenPrefix = []byte("token:")

func PurgeBucketTokens(db *database.PebbleDB) (int, error) {
	iter, err := db.NewIteratorWithPrefix(legacyTokenPrefix)
	if err != nil {
		return 0, fmt.Errorf("scan bucket tokens: %w", err)
	}

	var ops []database.BatchOp
	for iter.First(); iter.Valid(); iter.Next() {
		ops = append(ops, database.BatchOp{Key: bytes.Clone(iter.Key()), Delete: true})
	}
	if err := iter.Error(); err != nil {
		_ = iter.Close()
		return 0, fmt.Errorf("scan bucket tokens: %w", err)
	}
	if err := iter.Close(); err != nil {
		return 0, fmt.Errorf("close bucket token scan: %w", err)
	}

	if err := db.ApplyBatch(ops); err != nil {
		return 0, fmt.Errorf("delete %d bucket tokens: %w", len(ops), err)
	}
	return len(ops), nil
}
