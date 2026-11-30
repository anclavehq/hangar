package http

import (
	"os"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestMain(m *testing.M) {
	config.SetAllowUnauthenticatedAdminForTest(true)
	testutil.AllowUnauthenticatedAdmin = true
	os.Exit(m.Run())
}

func writeBucketDB(name string, data []byte) error {
	return database.LocalStore().Put([]byte("bucket:"+name), data)
}

func persistBucketRaw(t *testing.T, name string, data []byte) error {
	t.Helper()
	return writeBucketDB(name, data)
}
