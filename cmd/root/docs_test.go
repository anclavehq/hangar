package root

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIReferenceIsUpToDate(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "..", CLIReferencePath))
	if err != nil {
		t.Fatalf("read %s: %v", CLIReferencePath, err)
	}

	var got strings.Builder
	if err := WriteCLIReference(&got); err != nil {
		t.Fatalf("render CLI reference: %v", err)
	}

	if got.String() != string(want) {
		t.Errorf("%s is out of date: run `go run . docs cli > %s`", CLIReferencePath, CLIReferencePath)
	}
}
