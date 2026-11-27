package database

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
)

var localStore atomic.Pointer[PebbleDB]

func Init(dir string, syncWrites bool) error {
	path := filepath.Join(dir, "store")

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("create database directory %s: %w", filepath.Dir(path), err)
	}

	db, err := NewPebbleDBWithSync(path, syncWrites)
	if err != nil {
		return fmt.Errorf("open database %s: %w", path, err)
	}

	localStore.Store(db)
	return nil
}

func LocalStore() *PebbleDB {
	return localStore.Load()
}

func Close() error {
	db := localStore.Swap(nil)
	if db == nil {
		return nil
	}

	if err := db.Close(); err != nil {
		return fmt.Errorf("close database: %w", err)
	}
	return nil
}
