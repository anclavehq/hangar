package cluster

import "testing"

func TestIsReplicatedKeyrings(t *testing.T) {
	tests := []struct {
		name string
		key  string
		want bool
	}{
		{name: "sse-s3 keyring", key: "ssekr:keys:default", want: true},
		{name: "kms key", key: "ssekms:keys:hangar-default", want: true},
		{name: "object metadata", key: "meta:b/obj", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isReplicated([]byte(tt.key)); got != tt.want {
				t.Fatalf("isReplicated(%q)=%v want %v", tt.key, got, tt.want)
			}
		})
	}
}
