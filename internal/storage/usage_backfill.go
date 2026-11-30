package storage

import (
	"bytes"
	"fmt"

	"github.com/anclavehq/hangar/internal/database"
)

func BackfillUsageCounters() error {
	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}

	complete, err := db.Exist([]byte(usageCompleteKey))
	if err != nil {
		return fmt.Errorf("read usage backfill marker: %w", err)
	}
	if complete {
		return nil
	}

	unlock := lockAllUsageShards()
	defer unlock()

	ops, err := staleUsageDeletions(db)
	if err != nil {
		return err
	}

	totals, err := scanAllPointerUsage(db)
	if err != nil {
		return err
	}

	for bucket, usage := range totals {
		ops = append(ops, database.BatchOp{Key: usageShardKey(bucket, 0), Value: encodeUsage(usage)})
	}
	ops = append(ops, database.BatchOp{Key: []byte(usageCompleteKey), Value: []byte{1}})

	if err := db.ApplyBatch(ops); err != nil {
		return fmt.Errorf("write usage counters for %d buckets: %w", len(totals), err)
	}
	return nil
}

func InvalidateUsageCounters() error {
	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}

	if err := db.Delete([]byte(usageCompleteKey)); err != nil {
		return fmt.Errorf("clear usage backfill marker: %w", err)
	}
	return nil
}

func staleUsageDeletions(db *database.PebbleDB) ([]database.BatchOp, error) {
	it, err := db.NewIteratorWithPrefix([]byte(usagePrefix))
	if err != nil {
		return nil, fmt.Errorf("iterate usage counters: %w", err)
	}
	defer it.Close()

	var ops []database.BatchOp
	for it.First(); it.Valid(); it.Next() {
		ops = append(ops, database.BatchOp{Key: append([]byte(nil), it.Key()...), Delete: true})
	}

	if err := it.Error(); err != nil {
		return nil, fmt.Errorf("iterate usage counters: %w", err)
	}
	return ops, nil
}

func scanAllPointerUsage(db *database.PebbleDB) (map[string]BucketUsage, error) {
	it, err := db.NewIteratorWithPrefix([]byte(metadataPrefix))
	if err != nil {
		return nil, fmt.Errorf("iterate metadata: %w", err)
	}
	defer it.Close()

	totals := map[string]BucketUsage{}
	for it.First(); it.Valid(); it.Next() {
		bucket, _, found := bytes.Cut(it.Key()[len(metadataPrefix):], []byte("/"))
		if !found || len(bucket) == 0 {
			continue
		}

		u := pointerUsage(it.Value())
		if u.isZero() {
			continue
		}
		totals[string(bucket)] = totals[string(bucket)].add(u)
	}

	if err := it.Error(); err != nil {
		return nil, fmt.Errorf("iterate metadata: %w", err)
	}
	return totals, nil
}
