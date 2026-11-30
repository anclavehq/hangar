package http

import (
	"os"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestMain(m *testing.M) {
	config.SetAllowUnauthenticatedAdminForTest(true)
	testutil.AllowUnauthenticatedAdmin = true
	os.Exit(m.Run())
}
