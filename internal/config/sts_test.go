package config

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

const stsMasterKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

func oidcBlock(fields string) string {
	return "\n[security]\nmaster_key = \"" + stsMasterKey + "\"\n\n[sts]\nenabled = true\n\n[[sts.oidc]]\n" + fields
}

const validOIDC = "name = \"keycloak\"\nissuer = \"https://sso.example.com/realms/acme\"\naudiences = [\"hangar\"]\n"

func TestLoadServerConfigSTSProvider(t *testing.T) {
	resetConfigForTest(t)

	extra := oidcBlock(validOIDC + "jwks_url = \"https://sso.example.com/certs\"\nalgorithms = [\"ES256\"]\n\n[[sts.oidc]]\nname = \"local\"\nissuer = \"http://127.0.0.1:8081\"\naudiences = [\"a\", \"b\"]\n")
	if err := LoadServerConfig(writeConfigFile(t, t.TempDir(), extra)); err != nil {
		t.Fatalf("LoadServerConfig: %v", err)
	}

	if !STSEnabled() {
		t.Error("sts.enabled was not applied")
	}

	providers := STSOIDCProviders()
	if len(providers) != 2 {
		t.Fatalf("providers = %+v", providers)
	}
	if first := providers[0]; first.Name != "keycloak" || first.JWKSURL != "https://sso.example.com/certs" || !slices.Equal(first.Algorithms, []string{"ES256"}) {
		t.Errorf("first provider = %+v", first)
	}
	if second := providers[1]; !slices.Equal(second.Algorithms, defaultOIDCAlgorithms) || !slices.Equal(second.Audiences, []string{"a", "b"}) {
		t.Errorf("second provider = %+v, want the default algorithms", second)
	}

	providers[0].Audiences[0] = "mutated"
	if STSOIDCProviders()[0].Audiences[0] != "hangar" {
		t.Error("STSOIDCProviders must return a copy")
	}
}

func TestSTSIsDisabledByDefault(t *testing.T) {
	resetConfigForTest(t)

	if err := LoadServerConfig(writeConfigFile(t, t.TempDir(), "")); err != nil {
		t.Fatalf("LoadServerConfig: %v", err)
	}
	if STSEnabled() || len(STSOIDCProviders()) != 0 {
		t.Error("STS must be off and without providers unless configured")
	}
}

func TestLoadServerConfigRejectsInvalidSTS(t *testing.T) {
	tests := []struct {
		name    string
		extra   string
		wantErr string
	}{
		{name: "name missing", extra: oidcBlock("issuer = \"https://sso.example.com\"\naudiences = [\"a\"]\n"), wantErr: "sts.oidc[0].name"},
		{name: "name with spaces", extra: oidcBlock("name = \"a b\"\nissuer = \"https://sso.example.com\"\naudiences = [\"a\"]\n"), wantErr: "sts.oidc[0].name"},
		{name: "duplicate names", extra: oidcBlock(validOIDC) + "\n[[sts.oidc]]\n" + validOIDC, wantErr: "used by another provider"},
		{name: "issuer missing", extra: oidcBlock("name = \"k\"\naudiences = [\"a\"]\n"), wantErr: "sts.oidc[0].issuer"},
		{name: "issuer over http", extra: oidcBlock("name = \"k\"\nissuer = \"http://sso.example.com\"\naudiences = [\"a\"]\n"), wantErr: "must use https"},
		{name: "issuer over http to a lookalike of localhost", extra: oidcBlock("name = \"k\"\nissuer = \"http://localhost.evil.com\"\naudiences = [\"a\"]\n"), wantErr: "must use https"},
		{name: "issuer with credentials", extra: oidcBlock("name = \"k\"\nissuer = \"https://user:pw@sso.example.com\"\naudiences = [\"a\"]\n"), wantErr: "without credentials"},
		{name: "issuer is not a URL", extra: oidcBlock("name = \"k\"\nissuer = \"sso.example.com\"\naudiences = [\"a\"]\n"), wantErr: "sts.oidc[0].issuer"},
		{name: "jwks over http", extra: oidcBlock(validOIDC + "jwks_url = \"http://sso.example.com/certs\"\n"), wantErr: "sts.oidc[0].jwks_url"},
		{name: "no audience", extra: oidcBlock("name = \"k\"\nissuer = \"https://sso.example.com\"\n"), wantErr: "at least one audience"},
		{name: "empty audience", extra: oidcBlock("name = \"k\"\nissuer = \"https://sso.example.com\"\naudiences = [\"\"]\n"), wantErr: "must not be empty"},
		{name: "none algorithm", extra: oidcBlock(validOIDC + "algorithms = [\"none\"]\n"), wantErr: "not supported"},
		{name: "hmac algorithm", extra: oidcBlock(validOIDC + "algorithms = [\"HS256\"]\n"), wantErr: "not supported"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)

			err := LoadServerConfig(writeConfigFile(t, t.TempDir(), tt.extra))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("LoadServerConfig = %v, want an error containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestSTSNeedsAMasterKey(t *testing.T) {
	resetConfigForTest(t)

	err := LoadServerConfig(writeConfigFile(t, t.TempDir(), "\n[sts]\nenabled = true\n"))
	if err == nil || !strings.Contains(err.Error(), "security.master_key") {
		t.Fatalf("LoadServerConfig = %v, want a refusal that names security.master_key", err)
	}

	resetConfigForTest(t)

	if err := LoadServerConfig(writeConfigFile(t, t.TempDir(), "\n[sts]\nenabled = false\n")); err != nil {
		t.Errorf("a server without STS needs no master key: %v", err)
	}
}

func TestSTSAcceptsPlainHTTPOnlyForLoopback(t *testing.T) {
	for _, host := range []string{"http://127.0.0.1:9", "http://localhost:9", "http://[::1]:9"} {
		if err := ValidateOIDCURL(host); err != nil {
			t.Errorf("ValidateOIDCURL(%q) = %v", host, err)
		}
	}
	for _, host := range []string{"http://10.0.0.1", "http://example.com", "ftp://127.0.0.1", "https:///path", "https://h/#frag"} {
		if err := ValidateOIDCURL(host); err == nil {
			t.Errorf("ValidateOIDCURL(%q) was accepted", host)
		}
	}
}

func TestSTSEnabledFromEnvironment(t *testing.T) {
	resetConfigForTest(t)
	t.Setenv("HANGAR_STS_ENABLED", "true")

	loaded, err := Load(writeConfigFile(t, t.TempDir(), ""))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !loaded.cfg.STS.Enabled {
		t.Error("HANGAR_STS_ENABLED was not applied")
	}
}

func TestRenderListsSTSProviders(t *testing.T) {
	resetConfigForTest(t)

	loaded, err := Load(writeConfigFile(t, t.TempDir(), oidcBlock(validOIDC)))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	var out bytes.Buffer
	if err := loaded.Render(&out); err != nil {
		t.Fatalf("Render: %v", err)
	}

	rendered := out.String()
	for _, want := range []string{"[sts]", "enabled = true", "[[sts.oidc]]", `name = "keycloak"`, `issuer = "https://sso.example.com/realms/acme"`, `audiences = ["hangar"]`} {
		if !strings.Contains(rendered, want) {
			t.Errorf("rendered configuration lacks %q:\n%s", want, rendered)
		}
	}
}
