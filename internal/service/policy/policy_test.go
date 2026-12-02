package policy

import (
	"errors"
	"testing"
)

const publicRead = `{
	"Version": "2012-10-17",
	"Statement": [{
		"Sid": "PublicRead",
		"Effect": "Allow",
		"Principal": "*",
		"Action": ["s3:GetObject"],
		"Resource": ["arn:aws:s3:::site/*"]
	}]
}`

func mustParse(t *testing.T, raw, bucket string) *Document {
	t.Helper()

	doc, err := Parse([]byte(raw), bucket)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return doc
}

func TestParseRejectsInvalidPolicies(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{name: "not json", raw: `{`},
		{name: "bad version", raw: `{"Version":"2020-01-01","Statement":[]}`},
		{name: "no statement", raw: `{"Version":"2012-10-17","Statement":[]}`},
		{name: "bad effect", raw: `{"Version":"2012-10-17","Statement":{"Effect":"Maybe","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::b/*"}}`},
		{name: "missing principal", raw: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::b/*"}}`},
		{name: "non s3 action", raw: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"ec2:RunInstances","Resource":"arn:aws:s3:::b/*"}}`},
		{name: "foreign bucket", raw: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::other/*"}}`},
		{name: "unknown operator", raw: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::b/*","Condition":{"Maybe":{"aws:SourceIp":"1.2.3.4"}}}}`},
		{name: "bad cidr", raw: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::b/*","Condition":{"IpAddress":{"aws:SourceIp":"nope"}}}}`},
		{name: "unknown field", raw: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::b/*","Extra":1}}`},
		{name: "action and not action", raw: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","NotAction":"s3:PutObject","Resource":"arn:aws:s3:::b/*"}}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(tc.raw), "b"); !errors.Is(err, ErrMalformedPolicy) {
				t.Fatalf("err=%v want ErrMalformedPolicy", err)
			}
		})
	}
}

func TestParseRejectsOversizedPolicy(t *testing.T) {
	raw := make([]byte, maxPolicyBytes+1)
	if _, err := Parse(raw, "b"); !errors.Is(err, ErrPolicyTooLarge) {
		t.Fatalf("err=%v want ErrPolicyTooLarge", err)
	}
}

func TestEvaluate(t *testing.T) {
	tests := []struct {
		name   string
		policy string
		req    Request
		want   Decision
	}{
		{
			name:   "anonymous read allowed by public policy",
			policy: publicRead,
			req:    Request{Action: "s3:GetObject", Resource: ObjectResource("site", "index.html")},
			want:   Allowed,
		},
		{
			name:   "action outside the statement is not applicable",
			policy: publicRead,
			req:    Request{Action: "s3:PutObject", Resource: ObjectResource("site", "index.html")},
			want:   NotApplicable,
		},
		{
			name:   "bucket resource does not match object pattern",
			policy: publicRead,
			req:    Request{Action: "s3:GetObject", Resource: BucketResource("site")},
			want:   NotApplicable,
		},
		{
			name: "deny wins over allow",
			policy: `{"Version":"2012-10-17","Statement":[
				{"Effect":"Allow","Principal":"*","Action":"s3:*","Resource":"arn:aws:s3:::site/*"},
				{"Effect":"Deny","Principal":"*","Action":"s3:DeleteObject","Resource":"arn:aws:s3:::site/*"}]}`,
			req:  Request{Principal: "AKID", Action: "s3:DeleteObject", Resource: ObjectResource("site", "a")},
			want: Denied,
		},
		{
			name:   "named principal by access key id",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"AWS":["AKIDREADER"]},"Action":"s3:Get*","Resource":"arn:aws:s3:::site/*"}}`,
			req:    Request{Principal: "AKIDREADER", Action: "s3:GetObjectTagging", Resource: ObjectResource("site", "a")},
			want:   Allowed,
		},
		{
			name:   "named principal by arn",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"AWS":"arn:aws:iam::000000000000:user/AKIDREADER"},"Action":"s3:GetObject","Resource":"arn:aws:s3:::site/*"}}`,
			req:    Request{Principal: "AKIDREADER", Action: "s3:GetObject", Resource: ObjectResource("site", "a")},
			want:   Allowed,
		},
		{
			name:   "named principal does not cover anonymous",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"AWS":"AKIDREADER"},"Action":"s3:GetObject","Resource":"arn:aws:s3:::site/*"}}`,
			req:    Request{Action: "s3:GetObject", Resource: ObjectResource("site", "a")},
			want:   NotApplicable,
		},
		{
			name:   "not principal denies everyone else",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Deny","NotPrincipal":{"AWS":"AKIDADMIN"},"Action":"s3:DeleteObject","Resource":"arn:aws:s3:::site/*"}}`,
			req:    Request{Principal: "AKIDOTHER", Action: "s3:DeleteObject", Resource: ObjectResource("site", "a")},
			want:   Denied,
		},
		{
			name:   "not principal spares the listed key",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Deny","NotPrincipal":{"AWS":"AKIDADMIN"},"Action":"s3:DeleteObject","Resource":"arn:aws:s3:::site/*"}}`,
			req:    Request{Principal: "AKIDADMIN", Action: "s3:DeleteObject", Resource: ObjectResource("site", "a")},
			want:   NotApplicable,
		},
		{
			name:   "ip condition inside range",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::site/*","Condition":{"IpAddress":{"aws:SourceIp":"10.0.0.0/8"}}}}`,
			req:    Request{Action: "s3:GetObject", Resource: ObjectResource("site", "a"), Context: map[string][]string{"aws:sourceip": {"10.1.2.3"}}},
			want:   Allowed,
		},
		{
			name:   "ip condition outside range",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::site/*","Condition":{"IpAddress":{"aws:SourceIp":"10.0.0.0/8"}}}}`,
			req:    Request{Action: "s3:GetObject", Resource: ObjectResource("site", "a"), Context: map[string][]string{"aws:sourceip": {"192.168.1.1"}}},
			want:   NotApplicable,
		},
		{
			name:   "deny insecure transport",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:*","Resource":["arn:aws:s3:::site","arn:aws:s3:::site/*"],"Condition":{"Bool":{"aws:SecureTransport":"false"}}}}`,
			req:    Request{Principal: "AKID", Action: "s3:ListBucket", Resource: BucketResource("site"), Context: map[string][]string{"aws:securetransport": {"false"}}},
			want:   Denied,
		},
		{
			name:   "list restricted by prefix",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:ListBucket","Resource":"arn:aws:s3:::site","Condition":{"StringLike":{"s3:prefix":"public/*"}}}}`,
			req:    Request{Action: "s3:ListBucket", Resource: BucketResource("site"), Context: map[string][]string{"s3:prefix": {"public/img"}}},
			want:   Allowed,
		},
		{
			name:   "negated operator holds on a missing key",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::site/*","Condition":{"StringNotEquals":{"aws:Referer":"https://example.com/"}}}}`,
			req:    Request{Action: "s3:GetObject", Resource: ObjectResource("site", "a")},
			want:   Denied,
		},
		{
			name:   "negated operator with several values",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::site/*","Condition":{"StringNotEquals":{"aws:Referer":["https://a/","https://b/"]}}}}`,
			req:    Request{Action: "s3:GetObject", Resource: ObjectResource("site", "a"), Context: map[string][]string{"aws:referer": {"https://b/"}}},
			want:   NotApplicable,
		},
		{
			name:   "if exists ignores a missing key",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::site/*","Condition":{"StringEqualsIfExists":{"aws:Referer":"https://a/"}}}}`,
			req:    Request{Action: "s3:GetObject", Resource: ObjectResource("site", "a")},
			want:   Allowed,
		},
		{
			name:   "null condition matches a missing key",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:PutObject","Resource":"arn:aws:s3:::site/*","Condition":{"Null":{"s3:x-amz-server-side-encryption":"true"}}}}`,
			req:    Request{Principal: "AKID", Action: "s3:PutObject", Resource: ObjectResource("site", "a")},
			want:   Denied,
		},
		{
			name:   "for all values over request tags",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:PutObject","Resource":"arn:aws:s3:::site/*","Condition":{"ForAllValues:StringEquals":{"s3:RequestObjectTagKeys":["team","env"]}}}}`,
			req:    Request{Action: "s3:PutObject", Resource: ObjectResource("site", "a"), Context: map[string][]string{"s3:requestobjecttagkeys": {"team", "owner"}}},
			want:   NotApplicable,
		},
		{
			name:   "for any value over request tags",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:PutObject","Resource":"arn:aws:s3:::site/*","Condition":{"ForAnyValue:StringEquals":{"s3:RequestObjectTagKeys":["team"]}}}}`,
			req:    Request{Action: "s3:PutObject", Resource: ObjectResource("site", "a"), Context: map[string][]string{"s3:requestobjecttagkeys": {"team", "owner"}}},
			want:   Allowed,
		},
		{
			name:   "numeric condition on max keys",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:ListBucket","Resource":"arn:aws:s3:::site","Condition":{"NumericGreaterThan":{"s3:max-keys":"100"}}}}`,
			req:    Request{Action: "s3:ListBucket", Resource: BucketResource("site"), Context: map[string][]string{"s3:max-keys": {"500"}}},
			want:   Denied,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bucketName := "site"
			if got := mustParse(t, tc.policy, bucketName).Evaluate(tc.req); got != tc.want {
				t.Fatalf("Evaluate=%v want %v", got, tc.want)
			}
		})
	}
}

func TestIsPublic(t *testing.T) {
	tests := []struct {
		name   string
		policy string
		want   bool
	}{
		{name: "anyone may read", policy: publicRead, want: true},
		{
			name:   "anyone but only from a network",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::site/*","Condition":{"IpAddress":{"aws:SourceIp":"10.0.0.0/8"}}}}`,
			want:   false,
		},
		{
			name:   "anyone from every IPv4 address",
			policy: publicWithCondition(`{"IpAddress":{"aws:SourceIp":"0.0.0.0/0"}}`),
			want:   true,
		},
		{
			name:   "anyone from every IPv6 address",
			policy: publicWithCondition(`{"IpAddress":{"aws:SourceIp":"::/0"}}`),
			want:   true,
		},
		{
			name:   "anyone from an IPv4 block broader than /8",
			policy: publicWithCondition(`{"IpAddress":{"aws:SourceIp":"10.0.0.0/7"}}`),
			want:   true,
		},
		{
			name:   "anyone from one narrow and one broad block",
			policy: publicWithCondition(`{"IpAddress":{"aws:SourceIp":["192.168.1.0/24","0.0.0.0/1"]}}`),
			want:   true,
		},
		{
			name:   "anyone from every IPv4-mapped IPv6 address",
			policy: publicWithCondition(`{"IpAddress":{"aws:SourceIp":"::ffff:0.0.0.0/96"}}`),
			want:   true,
		},
		{
			name:   "anyone from an IPv6 /32",
			policy: publicWithCondition(`{"IpAddress":{"aws:SourceIp":"2001:db8::/32"}}`),
			want:   false,
		},
		{
			name:   "anyone from an IPv6 block broader than /32",
			policy: publicWithCondition(`{"IpAddress":{"aws:SourceIp":"2001:db8::/31"}}`),
			want:   true,
		},
		{
			name:   "anyone from a single address",
			policy: publicWithCondition(`{"IpAddress":{"aws:SourceIp":"203.0.113.7"}}`),
			want:   false,
		},
		{
			name:   "anyone outside a network",
			policy: publicWithCondition(`{"NotIpAddress":{"aws:SourceIp":"10.0.0.0/8"}}`),
			want:   true,
		},
		{
			name:   "anyone with a wildcard principal ARN",
			policy: publicWithCondition(`{"ArnLike":{"aws:PrincipalArn":"*"}}`),
			want:   true,
		},
		{
			name:   "anyone with a partial wildcard source account",
			policy: publicWithCondition(`{"StringLike":{"aws:SourceAccount":"1234?"}}`),
			want:   true,
		},
		{
			name:   "anyone from a named source account",
			policy: publicWithCondition(`{"StringEquals":{"aws:SourceAccount":"123456789012"}}`),
			want:   false,
		},
		{
			name:   "anyone with an optional source VPC",
			policy: publicWithCondition(`{"StringEqualsIfExists":{"aws:SourceVpc":"vpc-1"}}`),
			want:   true,
		},
		{
			name:   "named principal only",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"AWS":"AKID"},"Action":"s3:GetObject","Resource":"arn:aws:s3:::site/*"}}`,
			want:   false,
		},
		{
			name:   "deny only",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::site/*"}}`,
			want:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := mustParse(t, tc.policy, "site").IsPublic(); got != tc.want {
				t.Fatalf("IsPublic=%v want %v", got, tc.want)
			}
		})
	}
}

func publicWithCondition(condition string) string {
	return `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::site/*","Condition":` + condition + `}}`
}

func TestWildcardMatch(t *testing.T) {
	tests := []struct {
		pattern, value string
		want           bool
	}{
		{"*", "", true},
		{"site/*", "site/a/b.txt", true},
		{"site/*.jpg", "site/a/b.jpg", true},
		{"site/*.jpg", "site/a/b.png", false},
		{"site/?.txt", "site/a.txt", true},
		{"site/?.txt", "site/ab.txt", false},
		{"s3:get*", "s3:getobject", true},
	}

	for _, tc := range tests {
		t.Run(tc.pattern+"~"+tc.value, func(t *testing.T) {
			if got := wildcardMatch(tc.pattern, tc.value); got != tc.want {
				t.Fatalf("wildcardMatch(%q, %q)=%v want %v", tc.pattern, tc.value, got, tc.want)
			}
		})
	}
}

func TestParseIdentity(t *testing.T) {
	statement := func(extra string) string {
		return `{"Version":"2012-10-17","Statement":[{"Effect":"Allow",` + extra + `"Action":"s3:GetObject","Resource":"arn:aws:s3:::data/*"}]}`
	}

	tests := []struct {
		name     string
		document string
		wantErr  bool
	}{
		{"plain statement", statement(``), false},
		{"principal is refused", statement(`"Principal":"*",`), true},
		{"not principal is refused", statement(`"NotPrincipal":{"AWS":"x"},`), true},
		{"star resource", `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:*","Resource":"*"}]}`, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseIdentity([]byte(tt.document))
			if (err != nil) != tt.wantErr {
				t.Errorf("ParseIdentity error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && !errors.Is(err, ErrMalformedPolicy) {
				t.Errorf("error %v does not wrap ErrMalformedPolicy", err)
			}
		})
	}
}

func TestIdentityDocumentMatchesAnyCaller(t *testing.T) {
	doc, err := ParseIdentity([]byte(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::data/*"}]}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	for _, principal := range []string{"", "AKIA1", "other"} {
		got := doc.Evaluate(Request{Principal: principal, Action: "s3:GetObject", Resource: ObjectResource("data", "k")})
		if got != Allowed {
			t.Errorf("principal %q: %v, want Allowed", principal, got)
		}
	}
}
