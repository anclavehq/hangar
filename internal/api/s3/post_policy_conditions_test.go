package s3

import (
	"encoding/json"
	"testing"
)

func TestValidatePolicyConditions(t *testing.T) {
	form := map[string][]string{
		"key":          {"uploads/${filename}"},
		"content-type": {"image/png"},
	}

	tests := []struct {
		name       string
		conditions string
		objectKey  string
		wantErr    bool
	}{
		{name: "starts-with key checks substituted key", conditions: `[["starts-with", "$key", "uploads/"]]`, objectKey: "uploads/cat.png"},
		{name: "starts-with key uses substituted key", conditions: `[["starts-with", "$key", "uploads/cat"]]`, objectKey: "uploads/cat.png"},
		{name: "eq key compares substituted key", conditions: `[["eq", "$key", "uploads/cat.png"]]`, objectKey: "uploads/cat.png"},
		{name: "eq key accepts the signed key template", conditions: `[["eq", "$key", "uploads/${filename}"]]`, objectKey: "uploads/cat.png"},
		{name: "object form key accepts the signed key template", conditions: `[{"key": "uploads/${filename}"}]`, objectKey: "uploads/cat.png"},
		{name: "eq key rejects another template", conditions: `[["eq", "$key", "other/${filename}"]]`, objectKey: "uploads/cat.png", wantErr: true},
		{name: "starts-with key rejects template only prefix", conditions: `[["starts-with", "$key", "uploads/${file"]]`, objectKey: "uploads/cat.png", wantErr: true},
		{name: "object form key", conditions: `[{"key": "uploads/cat.png"}]`, objectKey: "uploads/cat.png"},
		{name: "unknown operator rejected", conditions: `[["matches", "$key", ".*"]]`, objectKey: "uploads/cat.png", wantErr: true},
		{name: "eq with missing operand rejected", conditions: `[["eq", "$key"]]`, objectKey: "uploads/cat.png", wantErr: true},
		{name: "scalar condition rejected", conditions: `["oops"]`, objectKey: "uploads/cat.png", wantErr: true},
		{name: "content type eq", conditions: `[["eq", "$Content-Type", "image/png"]]`, objectKey: "uploads/cat.png"},
		{name: "content length range", conditions: `[["content-length-range", 1, 10]]`, objectKey: "uploads/cat.png"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var conditions []json.RawMessage
			if err := json.Unmarshal([]byte(tc.conditions), &conditions); err != nil {
				t.Fatalf("conditions json: %v", err)
			}

			err := validatePolicyConditions(conditions, "b", tc.objectKey, 5, form)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
		})
	}
}
