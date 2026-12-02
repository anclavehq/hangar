package root

import (
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/service/iam"
)

const cliReadPolicy = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject"],"Resource":["arn:aws:s3:::photos/*"]}]}`

func TestIAMWorkflow(t *testing.T) {
	s := newCLIServer(t)

	s.mustRun(t, "iam", "user", "create", "alice")
	if res := s.runWith(t, invocation{stdin: cliReadPolicy}, "iam", "policy", "create", "photos-read", "-f", "-"); res.exit != cmdutil.ExitOK {
		t.Fatalf("policy create: exit %d stderr %q", res.exit, res.stderr)
	}
	s.mustRun(t, "iam", "user", "attach-policy", "alice", "photos-read")

	updatedPolicy := strings.Replace(cliReadPolicy, "photos", "albums", 1)
	if res := s.runWith(t, invocation{stdin: updatedPolicy}, "iam", "policy", "update", "photos-read", "-f", "-"); res.exit != cmdutil.ExitOK {
		t.Fatalf("policy update: exit %d stderr %q", res.exit, res.stderr)
	}
	if res := s.runWith(t, invocation{stdin: updatedPolicy}, "iam", "policy", "update", "missing", "-f", "-"); res.exit != cmdutil.ExitNotFound {
		t.Errorf("policy update of an unknown policy: exit %d, want not found", res.exit)
	}

	s.mustRun(t, "iam", "group", "create", "analysts")
	s.mustRun(t, "iam", "group", "add-member", "analysts", "alice")
	s.mustRun(t, "iam", "group", "attach-policy", "analysts", "photos-read")

	var user struct {
		Name     string   `json:"name"`
		Disabled bool     `json:"disabled"`
		Policies []string `json:"policies"`
		Groups   []string `json:"groups"`
	}
	decodeOne(t, s.mustRun(t, "iam", "user", "get", "alice", "-o", "json").stdout, &user)
	if user.Name != "alice" || user.Disabled || strings.Join(user.Policies, ",") != "photos-read" || strings.Join(user.Groups, ",") != "analysts" {
		t.Errorf("user = %+v", user)
	}

	var group struct {
		Members  []string `json:"members"`
		Policies []string `json:"policies"`
	}
	decodeOne(t, s.mustRun(t, "iam", "group", "get", "analysts", "-o", "json").stdout, &group)
	if strings.Join(group.Members, ",") != "alice" || strings.Join(group.Policies, ",") != "photos-read" {
		t.Errorf("group = %+v", group)
	}

	var document map[string]any
	decodeOne(t, s.mustRun(t, "iam", "policy", "get", "photos-read").stdout, &document)
	if document["Version"] != "2012-10-17" {
		t.Errorf("policy document = %v", document)
	}

	var key struct {
		AccessKeyID string `json:"access_key_id"`
		SecretKey   string `json:"secret_key"`
		User        string `json:"user"`
	}
	decodeOne(t, s.mustRun(t, "access-key", "create", "--user", "alice", "-o", "json").stdout, &key)
	if key.AccessKeyID == "" || key.SecretKey == "" || key.User != "alice" {
		t.Errorf("user key = %+v", key)
	}

	s.mustRun(t, "iam", "user", "disable", "alice")
	decodeOne(t, s.mustRun(t, "iam", "user", "get", "alice", "-o", "json").stdout, &user)
	if !user.Disabled {
		t.Errorf("user after disable = %+v", user)
	}
	s.mustRun(t, "iam", "user", "enable", "alice")

	for _, args := range [][]string{
		{"iam", "user", "list"},
		{"iam", "group", "list"},
		{"iam", "policy", "list"},
		{"access-key", "list"},
	} {
		if out := s.mustRun(t, args...).stdout; !strings.Contains(out, "alice") && args[1] != "policy" && args[0] != "access-key" {
			t.Errorf("%v does not list alice: %q", args, out)
		}
	}

	s.mustRun(t, "iam", "group", "remove-member", "analysts", "alice")
	s.mustRun(t, "iam", "group", "detach-policy", "analysts", "photos-read")
	s.mustRun(t, "iam", "user", "detach-policy", "alice", "photos-read")
	s.mustRun(t, "iam", "policy", "delete", "photos-read", "--yes")
	s.mustRun(t, "iam", "group", "delete", "analysts", "--yes")
	s.mustRun(t, "iam", "user", "delete", "alice", "--yes")

	if res := s.mustRun(t, "access-key", "list", "-o", "json"); strings.TrimSpace(res.stdout) != "[]" {
		t.Errorf("access keys left after the user is deleted: %q", res.stdout)
	}
}

func TestIAMErrorsMapToExitCodes(t *testing.T) {
	s := newCLIServer(t)
	s.mustRun(t, "iam", "user", "create", "alice")
	if res := s.runWith(t, invocation{stdin: cliReadPolicy}, "iam", "policy", "create", "photos-read", "-f", "-"); res.exit != cmdutil.ExitOK {
		t.Fatalf("policy create: exit %d stderr %q", res.exit, res.stderr)
	}

	tests := []struct {
		name  string
		stdin string
		args  []string
		want  int
	}{
		{name: "duplicate user", args: []string{"iam", "user", "create", "alice"}, want: cmdutil.ExitConflict},
		{name: "unknown user", args: []string{"iam", "user", "get", "ghost"}, want: cmdutil.ExitNotFound},
		{name: "unknown group", args: []string{"iam", "group", "get", "ghost"}, want: cmdutil.ExitNotFound},
		{name: "unknown policy", args: []string{"iam", "policy", "get", "ghost"}, want: cmdutil.ExitNotFound},
		{name: "invalid name", args: []string{"iam", "user", "create", "bad name"}, want: cmdutil.ExitError},
		{name: "policy needs a file", args: []string{"iam", "policy", "create", "x"}, want: cmdutil.ExitUsage},
		{name: "policy with a principal", stdin: `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"*"}]}`, args: []string{"iam", "policy", "create", "x", "-f", "-"}, want: cmdutil.ExitError},
		{name: "key for an unknown user", args: []string{"access-key", "create", "--user", "ghost"}, want: cmdutil.ExitNotFound},
		{name: "user key with permissions", args: []string{"access-key", "create", "--user", "alice", "--perm", "read"}, want: cmdutil.ExitUsage},
		{name: "key without perm or user", args: []string{"access-key", "create"}, want: cmdutil.ExitUsage},
		{name: "delete without confirmation", args: []string{"iam", "user", "delete", "alice"}, want: cmdutil.ExitUsage},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if res := s.runWith(t, invocation{stdin: tt.stdin}, tt.args...); res.exit != tt.want {
				t.Errorf("exit %d stderr %q, want %d", res.exit, res.stderr, tt.want)
			}
		})
	}

	s.mustRun(t, "iam", "user", "attach-policy", "alice", "photos-read")
	if res := s.run(t, "iam", "policy", "delete", "photos-read", "--yes"); res.exit != cmdutil.ExitConflict {
		t.Errorf("delete of an attached policy: exit %d stderr %q, want a conflict", res.exit, res.stderr)
	}
}

const cliTrust = `[{"type":"user","name":"alice"},{"type":"oidc","provider":"keycloak","claims":{"groups":["dev"]}}]`

func TestIAMRoleWorkflow(t *testing.T) {
	s := newCLIServer(t)

	s.mustRun(t, "iam", "user", "create", "alice")
	if res := s.runWith(t, invocation{stdin: cliReadPolicy}, "iam", "policy", "create", "photos-read", "-f", "-"); res.exit != cmdutil.ExitOK {
		t.Fatalf("policy create: exit %d stderr %q", res.exit, res.stderr)
	}

	s.mustRun(t, "iam", "role", "create", "analysts", "--max-session-seconds", "7200")
	s.mustRun(t, "iam", "role", "attach-policy", "analysts", "photos-read")
	if res := s.runWith(t, invocation{stdin: cliTrust}, "iam", "role", "set-trust", "analysts", "-f", "-"); res.exit != cmdutil.ExitOK {
		t.Fatalf("set-trust: exit %d stderr %q", res.exit, res.stderr)
	}

	var role struct {
		Name              string `json:"name"`
		MaxSessionSeconds int    `json:"max_session_seconds"`
		Trust             []struct {
			Type     string              `json:"type"`
			Name     string              `json:"name"`
			Provider string              `json:"provider"`
			Claims   map[string][]string `json:"claims"`
		} `json:"trust"`
	}
	decodeOne(t, s.mustRun(t, "iam", "role", "get", "analysts", "-o", "json").stdout, &role)
	if role.Name != "analysts" || role.MaxSessionSeconds != 7200 || len(role.Trust) != 2 || role.Trust[0].Name != "alice" || role.Trust[1].Claims["groups"][0] != "dev" {
		t.Errorf("role = %+v", role)
	}

	text := s.mustRun(t, "iam", "role", "get", "analysts").stdout
	for _, want := range []string{"7200 seconds", "photos-read", "user alice", "oidc keycloak"} {
		if !strings.Contains(text, want) {
			t.Errorf("role get lacks %q: %s", want, text)
		}
	}
	if out := s.mustRun(t, "iam", "role", "list").stdout; !strings.Contains(out, "analysts") {
		t.Errorf("role list = %q", out)
	}

	if res := s.run(t, "iam", "policy", "delete", "photos-read", "--yes"); res.exit != cmdutil.ExitConflict {
		t.Errorf("delete of a policy attached to a role: exit %d, want a conflict", res.exit)
	}
	s.mustRun(t, "iam", "role", "detach-policy", "analysts", "photos-read")
	s.mustRun(t, "iam", "policy", "delete", "photos-read", "--yes")

	if res := s.run(t, "iam", "role", "delete", "analysts"); res.exit != cmdutil.ExitUsage {
		t.Errorf("delete without confirmation: exit %d, want usage", res.exit)
	}
	s.mustRun(t, "iam", "role", "delete", "analysts", "--yes")
	if res := s.run(t, "iam", "role", "get", "analysts"); res.exit != cmdutil.ExitNotFound {
		t.Errorf("get after delete: exit %d, want not found", res.exit)
	}
}

func TestIAMRoleErrorsMapToExitCodes(t *testing.T) {
	s := newCLIServer(t)
	s.mustRun(t, "iam", "role", "create", "analysts")

	tests := []struct {
		name  string
		stdin string
		args  []string
		want  int
	}{
		{name: "duplicate role", args: []string{"iam", "role", "create", "analysts"}, want: cmdutil.ExitConflict},
		{name: "unknown role", args: []string{"iam", "role", "get", "ghost"}, want: cmdutil.ExitNotFound},
		{name: "invalid name", args: []string{"iam", "role", "create", "bad name"}, want: cmdutil.ExitError},
		{name: "session length too short", args: []string{"iam", "role", "create", "short", "--max-session-seconds", "60"}, want: cmdutil.ExitError},
		{name: "unknown policy", args: []string{"iam", "role", "attach-policy", "analysts", "ghost"}, want: cmdutil.ExitNotFound},
		{name: "trust needs a file", args: []string{"iam", "role", "set-trust", "analysts"}, want: cmdutil.ExitUsage},
		{name: "trust that is not an array", stdin: `{"type":"user","name":"alice"}`, args: []string{"iam", "role", "set-trust", "analysts", "-f", "-"}, want: cmdutil.ExitError},
		{name: "trust with an unknown field", stdin: `[{"type":"user","name":"alice","any":"*"}]`, args: []string{"iam", "role", "set-trust", "analysts", "-f", "-"}, want: cmdutil.ExitError},
		{name: "trust with an unknown type", stdin: `[{"type":"saml"}]`, args: []string{"iam", "role", "set-trust", "analysts", "-f", "-"}, want: cmdutil.ExitError},
		{name: "trust of an unknown role", stdin: `[]`, args: []string{"iam", "role", "set-trust", "ghost", "-f", "-"}, want: cmdutil.ExitNotFound},
		{name: "revoke an unknown session", args: []string{"iam", "session", "revoke", "HSTSUNKNOWN"}, want: cmdutil.ExitNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if res := s.runWith(t, invocation{stdin: tt.stdin}, tt.args...); res.exit != tt.want {
				t.Errorf("exit %d stderr %q, want %d", res.exit, res.stderr, tt.want)
			}
		})
	}
}

func TestIAMSessionListAndRevoke(t *testing.T) {
	s := newCLIServer(t)
	s.mustRun(t, "iam", "role", "create", "analysts")

	if res := s.mustRun(t, "iam", "session", "list"); !strings.Contains(res.stdout+res.stderr, "No sessions") {
		t.Errorf("empty list = %q %q", res.stdout, res.stderr)
	}

	issued, err := iam.CreateSession(iam.NewSession{
		Role:        "analysts",
		SessionName: "alice-session",
		Source:      iam.SessionSource{Type: iam.SourceOIDC, Provider: "keycloak", Subject: "u1"},
		Now:         time.Now(),
		Duration:    time.Hour,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	listed := s.mustRun(t, "iam", "session", "list").stdout
	for _, want := range []string{issued.AccessKeyID, "analysts", "alice-session", "oidc keycloak u1"} {
		if !strings.Contains(listed, want) {
			t.Errorf("session list lacks %q: %s", want, listed)
		}
	}
	for _, secret := range []string{issued.SecretKey, issued.Token} {
		if strings.Contains(listed, secret) {
			t.Error("the session list prints a credential")
		}
	}

	var sessions []struct {
		AccessKeyID string `json:"access_key_id"`
		Role        string `json:"role"`
	}
	decodeOne(t, s.mustRun(t, "iam", "session", "list", "-o", "json").stdout, &sessions)
	if len(sessions) != 1 || sessions[0].AccessKeyID != issued.AccessKeyID || sessions[0].Role != "analysts" {
		t.Errorf("json list = %+v", sessions)
	}

	s.mustRun(t, "iam", "session", "revoke", issued.AccessKeyID)
	if _, err := iam.LookupSession(issued.AccessKeyID); err == nil {
		t.Error("the session survived its revocation")
	}
}
