package root

import (
	"strings"

	"github.com/spf13/cobra"
)

const rootLong = `Hangar is a light, fast S3-compatible object store. This binary runs the server
and manages it through the admin API.

Start a server, then manage it from the same host:

  hangar server                                  # data in ./data, admin token generated
  hangar bucket create photos
  hangar access-key create --perm read,write --bucket photos

Admin commands reach the server at --server (default http://127.0.0.1:8080). The admin
token comes from --token, HANGAR_ADMIN_TOKEN, the file in HANGAR_ADMIN_TOKEN_FILE, or, for a
loopback server, data/secrets/admin-token under HANGAR_DATA_DIRECTORY.

Output is a table for people; -o json prints exactly one JSON document on stdout. Errors
go to stderr ({"error":{...}} with -o json). Exit codes: 0 ok, 1 error, 2 usage,
3 not found, 4 conflict, 5 authentication or permission, 6 server unavailable.
Destructive commands ask for confirmation on a terminal and refuse without --yes otherwise.`

type helpText struct {
	long    string
	example string
}

// helpTexts holds the long help and examples of each command, keyed by its path without "hangar".
var helpTexts = map[string]helpText{
	"server": {
		long:    "Start the S3 and admin listeners. Every configuration key is optional: with no file the server uses the defaults and the HANGAR_* environment, and on first start generates the admin token and master key into <data_directory>/secrets/.",
		example: "hangar server\nhangar server -c /etc/hangar/config.toml",
	},
	"status": {
		long:    "Show the health report of GET /status. Without a valid admin token the report holds only the status and the server version.",
		example: "hangar status\nhangar status -o json",
	},
	"healthcheck": {
		long:    "Send GET /healthz to the API listener named in the configuration and exit 1 when the answer is not 200 within 2 seconds. A wildcard bind address is probed on loopback; with TLS on, the probe skips certificate verification.",
		example: "hangar healthcheck -c /data/config.toml",
	},
	"version": {
		example: "hangar version\nhangar version -o json",
	},
	"completion": {
		example: "hangar completion bash > /etc/bash_completion.d/hangar\nhangar completion zsh > \"${fpath[1]}/_hangar\"\nhangar completion fish > ~/.config/fish/completions/hangar.fish",
	},
	"config init": {
		example: "hangar config init\nhangar config init --path /etc/hangar/config.toml",
	},
	"config check": {
		long:    "Validate the file and the HANGAR_* environment the way the server does. Exits 0 when valid and 1 otherwise; warnings go to stderr.",
		example: "hangar config check -c /etc/hangar/config.toml",
	},
	"config show": {
		long:    "Print the effective configuration as TOML with the source of each value (default, file, env, secrets file) as a comment. Secrets are redacted. The output is TOML in both output formats.",
		example: "hangar config show -c /etc/hangar/config.toml",
	},

	"bucket list": {
		example: "hangar bucket list\nhangar bucket list -o json",
	},
	"bucket create": {
		example: "hangar bucket create photos\nhangar bucket create assets --public",
	},
	"bucket get": {
		long:    "Show a bucket with its settings and, on a single node, its object count and size.",
		example: "hangar bucket get photos\nhangar bucket get photos -o json",
	},
	"bucket delete": {
		long:    "Delete a bucket. Without --force the bucket must be empty; with --force its objects are deleted too. Asks for confirmation unless --yes is passed.",
		example: "hangar bucket delete photos\nhangar bucket delete photos --force --yes",
	},
	"bucket encryption get":    {example: "hangar bucket encryption get photos"},
	"bucket encryption set":    {example: "hangar bucket encryption set photos\nhangar bucket encryption set photos --algorithm aws:kms --kms-key-id app"},
	"bucket encryption delete": {example: "hangar bucket encryption delete photos --yes"},
	"bucket policy get": {
		long:    "Print the policy document as JSON in both output formats, so it can be edited and sent back with set -f -.",
		example: "hangar bucket policy get site > policy.json",
	},
	"bucket policy set": {
		example: "hangar bucket policy set site -f policy.json\ncat policy.json | hangar bucket policy set site -f -",
	},
	"bucket policy delete": {example: "hangar bucket policy delete site --yes"},
	"bucket public-access-block get": {
		example: "hangar bucket public-access-block get photos",
	},
	"bucket public-access-block set": {
		long:    "Read the current public access block, change the settings you pass and write it back. A setting you do not pass keeps its value; pass --name=false to turn one off.",
		example: "hangar bucket public-access-block set photos --block-public-acls --block-public-policy\nhangar bucket public-access-block set photos --block-public-policy=false",
	},
	"bucket public-access-block delete": {example: "hangar bucket public-access-block delete photos --yes"},
	"bucket object-lock get":            {example: "hangar bucket object-lock get records"},
	"bucket object-lock set": {
		long:    "Enable object lock on a versioned bucket. Object lock cannot be turned off afterwards, which is why there is no delete. The default retention is set only when --default-mode is given.",
		example: "hangar bucket object-lock set records\nhangar bucket object-lock set records --default-mode GOVERNANCE --default-days 30",
	},
	"bucket website get":    {example: "hangar bucket website get site"},
	"bucket website set":    {example: "hangar bucket website set site --index index.html --error 404.html"},
	"bucket website delete": {example: "hangar bucket website delete site --yes"},
	"bucket logging get":    {example: "hangar bucket logging get photos"},
	"bucket logging set":    {example: "hangar bucket logging set photos --target-bucket logs --target-prefix photos/"},
	"bucket logging delete": {example: "hangar bucket logging delete photos --yes"},
	"bucket tagging get":    {example: "hangar bucket tagging get photos"},
	"bucket tagging set":    {example: "hangar bucket tagging set photos -t team=media -t env=prod"},
	"bucket tagging delete": {example: "hangar bucket tagging delete photos --yes"},
	"bucket cors get":       {example: "hangar bucket cors get site > cors.json"},
	"bucket cors set": {
		example: "hangar bucket cors set site -f cors.json\necho '{\"rules\":[{\"allowed_origins\":[\"*\"],\"allowed_methods\":[\"GET\"]}]}' | hangar bucket cors set site -f -",
	},
	"bucket cors delete":      {example: "hangar bucket cors delete site --yes"},
	"bucket lifecycle get":    {example: "hangar bucket lifecycle get logs > lifecycle.json"},
	"bucket lifecycle set":    {example: "hangar bucket lifecycle set logs -f lifecycle.json"},
	"bucket lifecycle delete": {example: "hangar bucket lifecycle delete logs --yes"},
	"bucket quota get":        {example: "hangar bucket quota get photos"},
	"bucket quota set": {
		example: "hangar bucket quota set photos --max-bytes 10737418240\nhangar bucket quota set photos --max-objects 100000",
	},
	"bucket quota delete":       {example: "hangar bucket quota delete photos --yes"},
	"bucket versioning get":     {example: "hangar bucket versioning get photos"},
	"bucket versioning enable":  {example: "hangar bucket versioning enable photos"},
	"bucket versioning suspend": {example: "hangar bucket versioning suspend photos"},
	"bucket public get":         {example: "hangar bucket public get assets"},
	"bucket public set":         {example: "hangar bucket public set assets --enabled=true\nhangar bucket public set assets --enabled=false"},
	"lifecycle run start":       {example: "hangar lifecycle run start"},
	"lifecycle run status":      {example: "hangar lifecycle run status -o json"},
	"storage status":            {example: "hangar storage status\nhangar storage status -o json"},
	"storage heal start":        {example: "hangar storage heal start"},
	"storage drive replace": {
		long:    "Format the empty directory at <path>, which must be the configured path of a missing drive, as its replacement, then rebuild its shards there in the background. Hangar never takes an empty directory into the drive set on its own: a disk that failed to mount leaves an empty mount point, and filling it would fill the system disk. The path is the drive's path on the server. Refused for a drive that is not missing, a directory that holds files or another drive set, and a directory on the same filesystem as its parent while the other drives have disks of their own.",
		example: "hangar storage drive replace /mnt/disk2\nhangar storage drive replace /mnt/disk2 --yes",
	},
	"storage heal status":     {example: "hangar storage heal status -o json"},
	"replication target list": {example: "hangar replication target list photos"},
	"replication target add": {
		long:    "Declare where a bucket replicates to and print the target ARN that replication rules name. The target's secret key is read from HANGAR_REMOTE_SECRET_KEY, else asked on the terminal without echo, else read from the first line of stdin; never from a flag.",
		example: "HANGAR_REMOTE_SECRET_KEY=... hangar replication target add photos --endpoint https://s3.backup.example --target-bucket photos-copy --access-key AKIA...",
	},
	"replication target delete": {example: "hangar replication target delete photos 3f2a9c --yes"},
	"replication rule get":      {example: "hangar replication rule get photos > rules.json"},
	"replication rule set":      {example: "hangar replication rule set photos -f rules.json"},
	"replication rule delete":   {example: "hangar replication rule delete photos --yes"},
	"replication resync":        {example: "hangar replication resync photos\nhangar replication resync photos --target arn:hangar:replication::3f2a9c:photos-copy"},
	"replication status":        {example: "hangar replication status\nhangar replication status photos -o json"},

	"access-key list": {example: "hangar access-key list"},
	"access-key create": {
		long: "Create an access key. The secret key is printed once, in both output formats: store it now, no command shows it again. " +
			"Permissions are read, write, delete, admin and replication; replication lets a key write versions with the version id and time of a source bucket, for the key a replication source uses on this server. " +
			"Without --bucket the key reaches every bucket. " +
			"With --user the key belongs to that user and takes no permissions or buckets: only the policies of the user, and of its groups, authorize it.",
		example: "hangar access-key create --perm read,write --bucket photos\nhangar access-key create --perm admin -o json\nhangar access-key create --user alice",
	},
	"access-key get": {example: "hangar access-key get GQ4DSNBTGI3TMOJQHA2T"},
	"access-key update": {
		long:    "Change the permissions, the bucket scope, or both. What you do not pass is kept: --perm replaces the permissions, --bucket replaces the scope, --all-buckets lifts it.",
		example: "hangar access-key update GQ4DSNBTGI3TMOJQHA2T --bucket photos --bucket videos\nhangar access-key update GQ4DSNBTGI3TMOJQHA2T --perm read",
	},
	"access-key delete": {example: "hangar access-key delete GQ4DSNBTGI3TMOJQHA2T --yes"},

	"iam user create":         {example: "hangar iam user create alice"},
	"iam user list":           {example: "hangar iam user list"},
	"iam user get":            {example: "hangar iam user get alice"},
	"iam user delete":         {example: "hangar iam user delete alice --yes"},
	"iam user enable":         {example: "hangar iam user enable alice"},
	"iam user disable":        {example: "hangar iam user disable alice"},
	"iam user attach-policy":  {example: "hangar iam user attach-policy alice photos-read"},
	"iam user detach-policy":  {example: "hangar iam user detach-policy alice photos-read"},
	"iam group create":        {example: "hangar iam group create analysts"},
	"iam group list":          {example: "hangar iam group list"},
	"iam group get":           {example: "hangar iam group get analysts"},
	"iam group delete":        {example: "hangar iam group delete analysts --yes"},
	"iam group add-member":    {example: "hangar iam group add-member analysts alice"},
	"iam group remove-member": {example: "hangar iam group remove-member analysts alice"},
	"iam group attach-policy": {example: "hangar iam group attach-policy analysts photos-read"},
	"iam group detach-policy": {example: "hangar iam group detach-policy analysts photos-read"},
	"iam policy create": {
		long:    "Create a named identity policy from a JSON document in the IAM policy language, without a Principal element. Attach it to a user or a group to take effect. A policy cannot be changed: create another one, attach it, then detach and delete the old one.",
		example: "hangar iam policy create photos-read -f photos-read.json",
	},
	"iam policy update":      {example: "hangar iam policy update photos-read -f photos-read.json"},
	"iam policy list":        {example: "hangar iam policy list"},
	"iam policy get":         {example: "hangar iam policy get photos-read"},
	"iam policy delete":      {example: "hangar iam policy delete photos-read --yes"},
	"iam role create":        {example: "hangar iam role create analysts --max-session-seconds 7200"},
	"iam role list":          {example: "hangar iam role list"},
	"iam role get":           {example: "hangar iam role get analysts"},
	"iam role delete":        {example: "hangar iam role delete analysts --yes"},
	"iam role attach-policy": {example: "hangar iam role attach-policy analysts photos-read"},
	"iam role detach-policy": {example: "hangar iam role detach-policy analysts photos-read"},
	"iam role set-trust": {
		long:    "Replace the whole trust list of a role. The file is a JSON array. A user entry is {\"type\":\"user\",\"name\":\"alice\"}; an oidc entry names a provider from [[sts.oidc]] and the claims a token must carry, each matched exactly against one of the listed values.",
		example: "hangar iam role set-trust analysts -f trust.json",
	},
	"iam session list":   {example: "hangar iam session list"},
	"iam session revoke": {example: "hangar iam session revoke HSTSABCDEFGHIJKLMNOP"},

	"kms key list":    {example: "hangar kms key list"},
	"kms key create":  {example: "hangar kms key create app --description \"app uploads\""},
	"kms key get":     {example: "hangar kms key get hangar-default"},
	"kms key rotate":  {example: "hangar kms key rotate hangar-default"},
	"kms key enable":  {example: "hangar kms key enable app"},
	"kms key disable": {example: "hangar kms key disable app --yes"},
	"kms rewrap start": {
		long:    "Re-seal every stored data key under the latest version of its KMS key. Object data is not re-encrypted. An interrupted run resumes where it stopped.",
		example: "hangar kms rewrap start\nhangar kms rewrap start --bucket photos",
	},
	"kms rewrap status": {example: "hangar kms rewrap status"},

	"audit tail": {example: "hangar audit tail -n 20\nhangar audit tail -o json"},
	"backup create": {
		example: "hangar backup create /backups/hangar-2026-11-30 -c /etc/hangar/config.toml",
	},
	"backup restore": {
		example: "hangar backup restore /backups/hangar-2026-11-30 -c /etc/hangar/config.toml --yes",
	},
	"scrub run": {example: "hangar scrub run --dry-run\nhangar scrub run -c /etc/hangar/config.toml --rate 52428800"},

	"cluster": {
		long: "Set up, inspect and manage a cluster (beta). Every subcommand except init talks to the admin API and fails on a single-node server.",
	},
	"cluster init": {
		long:    "Print a [cluster] block with a fresh shared secret to paste into each node's configuration. The output is TOML in both output formats.",
		example: "hangar cluster init --node-id a --bind-addr 10.0.0.1:7000\nhangar cluster init --node-id b --seed 10.0.0.1:7000 --out cluster.toml",
	},
	"cluster status":           {example: "hangar cluster status"},
	"cluster node drain":       {example: "hangar cluster node drain c"},
	"cluster node remove":      {example: "hangar cluster node remove c --yes"},
	"cluster layout get":       {example: "hangar cluster layout get -o json > layout.json"},
	"cluster layout apply":     {example: "hangar cluster layout apply -f layout.json"},
	"cluster anti-entropy run": {example: "hangar cluster anti-entropy run"},
	"cluster deep-scrub run":   {example: "hangar cluster deep-scrub run"},
	"cluster secret status":    {example: "hangar cluster secret status"},
}

func applyHelp(root *cobra.Command) {
	root.Long = rootLong

	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		path := strings.TrimPrefix(cmd.CommandPath(), root.Name()+" ")
		if text, ok := helpTexts[path]; ok {
			if text.long != "" {
				cmd.Long = text.long
			}
			cmd.Example = indent(text.example)
		}
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(root)
}

func indent(example string) string {
	if example == "" {
		return ""
	}
	return "  " + strings.ReplaceAll(example, "\n", "\n  ")
}
