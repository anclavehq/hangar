package objectkey

import "testing"

func TestFromPath(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		want    string
		wantErr bool
	}{
		{name: "bucket only", path: "/bucket", want: ""},
		{name: "bucket trailing slash", path: "/bucket/", want: ""},
		{name: "plain key", path: "/bucket/a/b.txt", want: "a/b.txt"},
		{name: "parentheses", path: "/bucket/a%28b%29", want: "a(b)"},
		{name: "raw parentheses", path: "/bucket/a(b)", want: "a(b)"},
		{name: "space", path: "/bucket/a%20b", want: "a b"},
		{name: "plus stays literal", path: "/bucket/a+b", want: "a+b"},
		{name: "encoded plus", path: "/bucket/a%2Bb", want: "a+b"},
		{name: "unicode", path: "/bucket/%C3%A9t%C3%A9", want: "été"},
		{name: "double slash kept", path: "/bucket/a//b", want: "a//b"},
		{name: "dot segments kept", path: "/bucket/a/./b/../c", want: "a/./b/../c"},
		{name: "trailing slash kept", path: "/bucket/dir/", want: "dir/"},
		{name: "encoded slash", path: "/bucket/a%2Fb", want: "a/b"},
		{name: "literal percent", path: "/bucket/100%25", want: "100%"},
		{name: "invalid escape", path: "/bucket/a%zz", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FromPath(tc.path)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("FromPath(%q) = %q, want error", tc.path, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("FromPath(%q): %v", tc.path, err)
			}
			if got != tc.want {
				t.Fatalf("FromPath(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}
