package cmdutil

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func newTestRuntime(output string) (*Runtime, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	rt := NewRuntime(IO{In: strings.NewReader(""), Out: &stdout, Err: &stderr})
	rt.Options.Output = output
	return rt, &stdout, &stderr
}

func TestPrintListFormats(t *testing.T) {
	type item struct {
		Name string `json:"name"`
	}

	tests := []struct {
		name       string
		output     string
		items      []item
		wantStdout string
		wantStderr string
	}{
		{name: "table", output: FormatTable, items: []item{{Name: "a"}, {Name: ""}}, wantStdout: "NAME   SIZE\na      1\n-      1\n"},
		{name: "empty table goes to stderr", output: FormatTable, wantStderr: "No items.\n"},
		{name: "json array", output: FormatJSON, items: []item{{Name: "a"}}, wantStdout: "[\n  {\n    \"name\": \"a\"\n  }\n]\n"},
		{name: "empty json array", output: FormatJSON, items: []item{}, wantStdout: "[]\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt, stdout, stderr := newTestRuntime(tt.output)

			rows := make([][]string, 0, len(tt.items))
			for _, it := range tt.items {
				rows = append(rows, []string{it.Name, "1"})
			}

			if err := rt.PrintList(tt.items, []string{"name", "size"}, rows, "No items."); err != nil {
				t.Fatalf("PrintList: %v", err)
			}
			if stdout.String() != tt.wantStdout || stderr.String() != tt.wantStderr {
				t.Errorf("stdout=%q stderr=%q, want stdout=%q stderr=%q", stdout, stderr, tt.wantStdout, tt.wantStderr)
			}
		})
	}
}

func TestWriteObjectFlattens(t *testing.T) {
	v := map[string]any{
		"name":   "b",
		"checks": []map[string]any{{"name": "db", "ok": true}},
		"tags":   []string{"x", "y"},
		"quota":  map[string]any{"max_bytes": 10},
		"none":   nil,
	}

	var out bytes.Buffer
	if err := WriteObject(&out, v); err != nil {
		t.Fatalf("WriteObject: %v", err)
	}

	want := "checks[0].name:   db\nchecks[0].ok:     true\nname:             b\nnone:             -\nquota.max_bytes:  10\ntags:             x, y\n"
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", out.String(), want)
	}
}

func TestPrintDocumentIsJSONInBothFormats(t *testing.T) {
	for _, output := range []string{FormatTable, FormatJSON} {
		t.Run(output, func(t *testing.T) {
			rt, stdout, _ := newTestRuntime(output)
			if err := rt.PrintDocument([]byte(`{"Version":"2012-10-17"}`)); err != nil {
				t.Fatalf("PrintDocument: %v", err)
			}
			if !json.Valid(stdout.Bytes()) {
				t.Errorf("output is not JSON: %q", stdout)
			}
		})
	}
}

func TestBytes(t *testing.T) {
	tests := []struct {
		in   int64
		want string
	}{
		{in: 0, want: "0 B"},
		{in: 1023, want: "1023 B"},
		{in: 1536, want: "1.5 KiB"},
		{in: 10 << 30, want: "10.0 GiB"},
	}
	for _, tt := range tests {
		if got := Bytes(tt.in); got != tt.want {
			t.Errorf("Bytes(%d) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
