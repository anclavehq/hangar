package root

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/api/http"
	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/testutil"
)

const testToken = "cli-test-token"

type cliServer struct {
	url string
}

type cliResult struct {
	stdout string
	stderr string
	exit   int
}

type invocation struct {
	stdin    string
	terminal bool
}

func newCLIServer(t *testing.T) *cliServer {
	t.Helper()

	t.Setenv("HANGAR_ADMIN_TOKEN", "")
	t.Setenv("HANGAR_ADMIN_TOKEN_FILE", "")
	t.Setenv("HANGAR_DATA_DIRECTORY", "")
	t.Chdir(t.TempDir())

	testutil.SetupServer(t)
	config.SetAdminTokenForTest(testToken)
	t.Cleanup(func() { config.SetAdminTokenForTest("") })

	app := http.Router()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	serveErr := make(chan error, 1)
	go func() { serveErr <- app.Listener(ln) }()
	t.Cleanup(func() {
		_ = app.ShutdownWithTimeout(5 * time.Second)
		<-serveErr
	})

	return &cliServer{url: "http://" + ln.Addr().String()}
}

func (s *cliServer) run(t *testing.T, args ...string) cliResult {
	t.Helper()
	return s.runWith(t, invocation{}, args...)
}

func (s *cliServer) runWith(t *testing.T, in invocation, args ...string) cliResult {
	t.Helper()

	var stdout, stderr bytes.Buffer
	streams := cmdutil.IO{
		In:         strings.NewReader(in.stdin),
		Out:        &stdout,
		Err:        &stderr,
		InTerminal: in.terminal,
		Getenv:     func(string) string { return "" },
	}

	full := append([]string{"--server", s.url, "--token", testToken}, args...)
	exit := Run(full, streams)
	return cliResult{stdout: stdout.String(), stderr: stderr.String(), exit: exit}
}

func (s *cliServer) mustRun(t *testing.T, args ...string) cliResult {
	t.Helper()
	res := s.run(t, args...)
	if res.exit != cmdutil.ExitOK {
		t.Fatalf("hangar %s: exit %d, stderr %q", strings.Join(args, " "), res.exit, res.stderr)
	}
	return res
}

func decodeOne(t *testing.T, raw string, into any) {
	t.Helper()

	dec := json.NewDecoder(strings.NewReader(raw))
	if err := dec.Decode(into); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, raw)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("stdout holds more than one JSON document:\n%s", raw)
	}
}

func TestFlagsAfterArgumentsApply(t *testing.T) {
	s := newCLIServer(t)

	tests := []struct {
		name  string
		setup [][]string
		args  []string
		check func(t *testing.T)
	}{
		{
			name: "create with --public after the name",
			args: []string{"bucket", "create", "pub", "--public"},
			check: func(t *testing.T) {
				var got struct {
					Public bool `json:"public"`
				}
				decodeOne(t, s.mustRun(t, "bucket", "get", "pub", "-o", "json").stdout, &got)
				if !got.Public {
					t.Error("bucket pub is private, want public")
				}
			},
		},
		{
			name:  "delete with --yes after the name",
			setup: [][]string{{"bucket", "create", "gone"}},
			args:  []string{"bucket", "delete", "gone", "--yes"},
			check: func(t *testing.T) {
				if res := s.run(t, "bucket", "get", "gone"); res.exit != cmdutil.ExitNotFound {
					t.Errorf("bucket get gone: exit %d, want %d", res.exit, cmdutil.ExitNotFound)
				}
			},
		},
		{
			name: "global flag after the command",
			args: []string{"bucket", "list", "-o", "json"},
			check: func(t *testing.T) {
				var buckets []map[string]any
				decodeOne(t, s.mustRun(t, "bucket", "list", "--output=json").stdout, &buckets)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, args := range tt.setup {
				s.mustRun(t, args...)
			}
			s.mustRun(t, tt.args...)
			tt.check(t)
		})
	}
}

func TestJSONOutputIsOneDocument(t *testing.T) {
	s := newCLIServer(t)
	s.mustRun(t, "bucket", "create", "docs")
	s.mustRun(t, "bucket", "versioning", "enable", "docs")
	s.mustRun(t, "bucket", "tagging", "set", "docs", "-t", "team=web")
	s.mustRun(t, "bucket", "public-access-block", "set", "docs", "--block-public-acls")

	var key struct {
		AccessKeyID string `json:"access_key_id"`
		SecretKey   string `json:"secret_key"`
	}
	decodeOne(t, s.mustRun(t, "access-key", "create", "-p", "read", "-o", "json").stdout, &key)
	if key.AccessKeyID == "" || key.SecretKey == "" {
		t.Fatalf("access-key create JSON lacks the id or secret: %+v", key)
	}

	tests := []struct {
		name string
		args []string
		list bool
	}{
		{name: "bucket list", args: []string{"bucket", "list"}, list: true},
		{name: "bucket get", args: []string{"bucket", "get", "docs"}},
		{name: "bucket quota get", args: []string{"bucket", "quota", "get", "docs"}},
		{name: "bucket versioning get", args: []string{"bucket", "versioning", "get", "docs"}},
		{name: "bucket public get", args: []string{"bucket", "public", "get", "docs"}},
		{name: "bucket tagging get", args: []string{"bucket", "tagging", "get", "docs"}, list: true},
		{name: "bucket public-access-block get", args: []string{"bucket", "public-access-block", "get", "docs"}},
		{name: "access-key list", args: []string{"access-key", "list"}, list: true},
		{name: "access-key get", args: []string{"access-key", "get", key.AccessKeyID}},
		{name: "replication target list", args: []string{"replication", "target", "list", "docs"}, list: true},
		{name: "replication status", args: []string{"replication", "status"}, list: true},
		{name: "audit tail", args: []string{"audit", "tail"}, list: true},
		{name: "status", args: []string{"status"}},
		{name: "version", args: []string{"version"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := s.run(t, append(tt.args, "-o", "json")...)
			if res.exit != cmdutil.ExitOK && tt.name != "audit tail" {
				t.Fatalf("exit %d, stderr %q", res.exit, res.stderr)
			}
			if res.exit != cmdutil.ExitOK {
				var failure map[string]map[string]string
				decodeOne(t, res.stderr, &failure)
				return
			}

			if tt.list {
				var items []any
				decodeOne(t, res.stdout, &items)
				return
			}
			var object map[string]any
			decodeOne(t, res.stdout, &object)
		})
	}
}

func TestDestructiveCommandsNeedConfirmation(t *testing.T) {
	s := newCLIServer(t)

	tests := []struct {
		name   string
		setup  [][]string
		args   []string
		exists []string
	}{
		{
			name:   "bucket delete",
			setup:  [][]string{{"bucket", "create", "victim"}},
			args:   []string{"bucket", "delete", "victim"},
			exists: []string{"bucket", "get", "victim"},
		},
		{
			name:   "bucket tagging delete",
			setup:  [][]string{{"bucket", "create", "tagged"}, {"bucket", "tagging", "set", "tagged", "-t", "a=b"}},
			args:   []string{"bucket", "tagging", "delete", "tagged"},
			exists: []string{"bucket", "tagging", "get", "tagged"},
		},
		{
			name:   "bucket quota delete",
			setup:  [][]string{{"bucket", "create", "limited"}, {"bucket", "quota", "set", "limited", "--max-objects", "5"}},
			args:   []string{"bucket", "quota", "delete", "limited"},
			exists: []string{"bucket", "get", "limited"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, args := range tt.setup {
				s.mustRun(t, args...)
			}

			refused := s.run(t, tt.args...)
			if refused.exit != cmdutil.ExitUsage || !strings.Contains(refused.stderr, "--yes") || refused.stdout != "" {
				t.Fatalf("without --yes: exit %d stdout %q stderr %q, want exit 2 naming --yes", refused.exit, refused.stdout, refused.stderr)
			}
			s.mustRun(t, tt.exists...)

			declined := s.runWith(t, invocation{stdin: "n\n", terminal: true}, tt.args...)
			if declined.exit != cmdutil.ExitError || !strings.Contains(declined.stderr, "[y/N]") {
				t.Fatalf("answering n: exit %d stderr %q, want exit 1 after a prompt", declined.exit, declined.stderr)
			}
			s.mustRun(t, tt.exists...)

			s.mustRun(t, append(tt.args, "--yes")...)
		})
	}
}

func TestDeleteBucketPromptCountsObjects(t *testing.T) {
	s := newCLIServer(t)
	s.mustRun(t, "bucket", "create", "counted")

	res := s.runWith(t, invocation{stdin: "y\n", terminal: true}, "bucket", "delete", "counted", "--force")
	if res.exit != cmdutil.ExitOK {
		t.Fatalf("exit %d stderr %q", res.exit, res.stderr)
	}
	if !strings.Contains(res.stderr, `Delete bucket "counted" and its 0 objects? [y/N]`) {
		t.Errorf("prompt = %q, want the object count", res.stderr)
	}
}

func TestErrorsCarryHintsAndExitCodes(t *testing.T) {
	s := newCLIServer(t)
	s.mustRun(t, "bucket", "create", "taken")

	refusedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	refusedURL := "http://" + refusedLn.Addr().String()
	if err := refusedLn.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	tests := []struct {
		name     string
		args     []string
		wantExit int
		wantCode string
		wantHint string
	}{
		{name: "unknown bucket", args: []string{"bucket", "get", "ghost"}, wantExit: cmdutil.ExitNotFound, wantCode: "not_found", wantHint: "hangar bucket list"},
		{name: "existing bucket", args: []string{"bucket", "create", "taken"}, wantExit: cmdutil.ExitConflict, wantCode: "conflict"},
		{name: "wrong token", args: []string{"bucket", "list", "--token", "wrong"}, wantExit: cmdutil.ExitAuth, wantCode: "unauthorized", wantHint: "rejected the admin token from --token"},
		{name: "server down", args: []string{"bucket", "list", "--server", refusedURL}, wantExit: cmdutil.ExitUnavailable, wantCode: "connection_failed", wantHint: "is the server running?"},
		{name: "missing argument", args: []string{"bucket", "get"}, wantExit: cmdutil.ExitUsage, wantCode: "usage", wantHint: "hangar bucket get <bucket>"},
		{name: "unknown flag", args: []string{"bucket", "list", "--nope"}, wantExit: cmdutil.ExitUsage, wantCode: "usage", wantHint: "hangar bucket list"},
		{name: "unknown command", args: []string{"buckets"}, wantExit: cmdutil.ExitUsage, wantCode: "usage"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text := s.run(t, tt.args...)
			if text.exit != tt.wantExit || !strings.Contains(text.stderr, tt.wantHint) || !strings.HasPrefix(text.stderr, "error: ") {
				t.Errorf("table: exit %d stderr %q, want exit %d with %q", text.exit, text.stderr, tt.wantExit, tt.wantHint)
			}
			if text.stdout != "" {
				t.Errorf("table: stdout %q, want nothing", text.stdout)
			}

			asJSON := s.run(t, append(tt.args, "-o", "json")...)
			var doc struct {
				Error cmdutil.Failure `json:"error"`
			}
			decodeOne(t, asJSON.stderr, &doc)
			if asJSON.exit != tt.wantExit || doc.Error.Code != tt.wantCode || !strings.Contains(doc.Error.Hint, tt.wantHint) {
				t.Errorf("json: exit %d error %+v, want exit %d code %q hint %q", asJSON.exit, doc.Error, tt.wantExit, tt.wantCode, tt.wantHint)
			}
		})
	}
}

func TestMissingTokenHintNamesTheSources(t *testing.T) {
	s := newCLIServer(t)

	var stderr bytes.Buffer
	streams := cmdutil.IO{In: strings.NewReader(""), Out: io.Discard, Err: &stderr, Getenv: func(string) string { return "" }}

	if exit := Run([]string{"--server", s.url, "bucket", "list"}, streams); exit != cmdutil.ExitAuth {
		t.Fatalf("exit %d, want %d (stderr %q)", exit, cmdutil.ExitAuth, stderr.String())
	}
	if !strings.Contains(stderr.String(), "no admin token found") || !strings.Contains(stderr.String(), "HANGAR_ADMIN_TOKEN") {
		t.Errorf("stderr = %q, want a hint naming the token sources", stderr.String())
	}
}

func TestPublicAccessBlockSetKeepsUnspecifiedSettings(t *testing.T) {
	s := newCLIServer(t)
	s.mustRun(t, "bucket", "create", "pab")

	type block struct {
		BlockPublicAcls       bool `json:"block_public_acls"`
		IgnorePublicAcls      bool `json:"ignore_public_acls"`
		BlockPublicPolicy     bool `json:"block_public_policy"`
		RestrictPublicBuckets bool `json:"restrict_public_buckets"`
	}

	steps := []struct {
		args []string
		want block
	}{
		{args: []string{"--block-public-acls", "--block-public-policy"}, want: block{BlockPublicAcls: true, BlockPublicPolicy: true}},
		{args: []string{"--restrict-public-buckets"}, want: block{BlockPublicAcls: true, BlockPublicPolicy: true, RestrictPublicBuckets: true}},
		{args: []string{"--block-public-acls=false"}, want: block{BlockPublicPolicy: true, RestrictPublicBuckets: true}},
	}

	for _, step := range steps {
		s.mustRun(t, append([]string{"bucket", "public-access-block", "set", "pab"}, step.args...)...)

		var got block
		decodeOne(t, s.mustRun(t, "bucket", "public-access-block", "get", "pab", "-o", "json").stdout, &got)
		if got != step.want {
			t.Errorf("after set %v: %+v, want %+v", step.args, got, step.want)
		}
	}

	if res := s.run(t, "bucket", "public-access-block", "set", "pab"); res.exit != cmdutil.ExitUsage {
		t.Errorf("set without flags: exit %d, want %d", res.exit, cmdutil.ExitUsage)
	}
}

func TestAccessKeyUpdateChangesOnlyWhatIsPassed(t *testing.T) {
	s := newCLIServer(t)
	s.mustRun(t, "bucket", "create", "one")
	s.mustRun(t, "bucket", "create", "two")

	var created struct {
		AccessKeyID string `json:"access_key_id"`
	}
	decodeOne(t, s.mustRun(t, "access-key", "create", "-p", "read,write", "-b", "one", "-o", "json").stdout, &created)

	type key struct {
		Permissions []string `json:"permissions"`
		Buckets     []string `json:"buckets"`
	}

	steps := []struct {
		args []string
		want key
	}{
		{args: []string{"--bucket", "two"}, want: key{Permissions: []string{"read", "write"}, Buckets: []string{"two"}}},
		{args: []string{"--perm", "read"}, want: key{Permissions: []string{"read"}, Buckets: []string{"two"}}},
		{args: []string{"--all-buckets"}, want: key{Permissions: []string{"read"}, Buckets: []string{}}},
	}

	for _, step := range steps {
		s.mustRun(t, append([]string{"access-key", "update", created.AccessKeyID}, step.args...)...)

		var got key
		decodeOne(t, s.mustRun(t, "access-key", "get", created.AccessKeyID, "-o", "json").stdout, &got)
		if strings.Join(got.Permissions, ",") != strings.Join(step.want.Permissions, ",") || strings.Join(got.Buckets, ",") != strings.Join(step.want.Buckets, ",") {
			t.Errorf("after update %v: %+v, want %+v", step.args, got, step.want)
		}
	}
}

func TestPolicySetReadsStdin(t *testing.T) {
	s := newCLIServer(t)
	s.mustRun(t, "bucket", "create", "site")

	policy := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::site/*"}]}`
	if res := s.runWith(t, invocation{stdin: policy}, "bucket", "policy", "set", "site", "-f", "-"); res.exit != cmdutil.ExitOK {
		t.Fatalf("policy set: exit %d stderr %q", res.exit, res.stderr)
	}

	var got map[string]any
	decodeOne(t, s.mustRun(t, "bucket", "policy", "get", "site").stdout, &got)
	if got["Version"] != "2012-10-17" {
		t.Errorf("policy = %v, want the document sent on stdin", got)
	}
}

func TestDeprecatedAliasesWarnAndWork(t *testing.T) {
	s := newCLIServer(t)
	s.mustRun(t, "bucket", "create", "old")

	tests := []struct {
		name        string
		args        []string
		replacement string
	}{
		{name: "s3keys", args: []string{"s3keys", "list"}, replacement: "hangar access-key"},
		{name: "bucket remote", args: []string{"bucket", "remote", "list", "old"}, replacement: "hangar replication target"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := s.run(t, append(tt.args, "-o", "json")...)
			if res.exit != cmdutil.ExitOK {
				t.Fatalf("exit %d stderr %q", res.exit, res.stderr)
			}
			if !strings.Contains(res.stderr, "deprecated") || !strings.Contains(res.stderr, tt.replacement) {
				t.Errorf("stderr = %q, want a deprecation notice naming %q", res.stderr, tt.replacement)
			}

			var items []any
			decodeOne(t, res.stdout, &items)
		})
	}
}

func TestDeprecatedS3KeysUpdateKeepsReplaceSemantics(t *testing.T) {
	s := newCLIServer(t)
	s.mustRun(t, "bucket", "create", "scoped")

	var created struct {
		AccessKeyID string `json:"access_key_id"`
	}
	decodeOne(t, s.mustRun(t, "access-key", "create", "-p", "read", "-b", "scoped", "-o", "json").stdout, &created)

	s.mustRun(t, "s3keys", "update", created.AccessKeyID, "--perm", "read,write")

	var got struct {
		Buckets []string `json:"buckets"`
	}
	decodeOne(t, s.mustRun(t, "access-key", "get", created.AccessKeyID, "-o", "json").stdout, &got)
	if len(got.Buckets) != 0 {
		t.Errorf("buckets = %v, want every bucket as with the old s3keys update", got.Buckets)
	}
}

func TestBareKMSRewrapStillStartsAJob(t *testing.T) {
	s := newCLIServer(t)

	res := s.run(t, "kms", "rewrap", "--bucket", "ghost")
	if !strings.Contains(res.stderr, "deprecated") || !strings.Contains(res.stderr, "kms rewrap start") {
		t.Errorf("stderr = %q, want a deprecation notice naming kms rewrap start", res.stderr)
	}
	if res.exit == cmdutil.ExitUsage || res.exit == cmdutil.ExitOK && strings.Contains(res.stdout, "Usage:") {
		t.Errorf("exit %d stdout %q: the bare command must call the rewrap API, not print help", res.exit, res.stdout)
	}
}
