package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	sourceDefault    = "default"
	sourceFile       = "file"
	sourceOldDefault = "default of a data directory created before this release"
	envFileSuffix    = "_FILE"
)

var envAliases = map[string][]string{
	"api.admin_token":     {adminTokenEnvVariable},
	"security.master_key": {masterKeyEnvVariable},
}

var clientEnvVariables = []string{"HANGAR_SERVER", "HANGAR_REMOTE_SECRET_KEY"}

// LoadedConfig is a parsed configuration together with where each value came from. Loading it
// never writes to disk.
type LoadedConfig struct {
	Path      string
	FileFound bool
	Warnings  []string

	cfg     *serverConfig
	sources map[string]string
}

type legacyConfig struct {
	GarbageCollection struct {
		IntervalHours int `toml:"interval_hours"`
	} `toml:"garbage_collection"`
	Scrub struct {
		IntervalHours int `toml:"interval_hours"`
	} `toml:"scrub"`
	Lifecycle struct {
		IntervalHours int `toml:"interval_hours"`
	} `toml:"lifecycle"`
	RateLimit struct {
		WindowSec int `toml:"window_sec"`
	} `toml:"rate_limit"`
	Security struct {
		MasterKeyB64 string `toml:"master_key_b64"`
	} `toml:"security"`
	Cluster struct {
		Listen      string `toml:"listen"`
		HeartbeatMS int    `toml:"heartbeat_ms"`
	} `toml:"cluster"`
}

// keptDefault is a setting whose default changed to true. A data directory that already holds a
// store keeps the old default (false) unless the setting is given, so an upgrade does not turn
// the feature on by surprise.
type keptDefault struct {
	path    string
	feature string
	target  func(cfg *serverConfig) *bool
}

var keptDefaults = []keptDefault{
	{path: "s3.enabled", feature: "S3 API", target: func(cfg *serverConfig) *bool { return &cfg.S3.Enabled }},
	{path: "lifecycle.enabled", feature: "lifecycle scheduler", target: func(cfg *serverConfig) *bool { return &cfg.Lifecycle.Enabled }},
}

type deprecation struct {
	old   string
	new   string
	apply func(legacy *legacyConfig, cfg *serverConfig) error
}

var deprecations = []deprecation{
	{old: "garbage_collection.interval_hours", new: "gc.interval", apply: func(l *legacyConfig, cfg *serverConfig) error {
		if l.GarbageCollection.IntervalHours < 1 {
			return fmt.Errorf("garbage_collection.interval_hours must be at least 1 (got %d)", l.GarbageCollection.IntervalHours)
		}
		cfg.GC.Interval = Duration(time.Duration(l.GarbageCollection.IntervalHours) * time.Hour)
		return nil
	}},
	{old: "scrub.interval_hours", new: "scrub.interval", apply: func(l *legacyConfig, cfg *serverConfig) error {
		cfg.Scrub.Interval = Duration(time.Duration(l.Scrub.IntervalHours) * time.Hour)
		return nil
	}},
	{old: "lifecycle.interval_hours", new: "lifecycle.interval", apply: func(l *legacyConfig, cfg *serverConfig) error {
		if l.Lifecycle.IntervalHours > 0 {
			cfg.Lifecycle.Interval = Duration(time.Duration(l.Lifecycle.IntervalHours) * time.Hour)
		}
		return nil
	}},
	{old: "rate_limit.window_sec", new: "rate_limit.window", apply: func(l *legacyConfig, cfg *serverConfig) error {
		cfg.RateLimit.Window = Duration(time.Duration(l.RateLimit.WindowSec) * time.Second)
		return nil
	}},
	{old: "security.master_key_b64", new: "security.master_key", apply: func(l *legacyConfig, cfg *serverConfig) error {
		cfg.Security.MasterKey = l.Security.MasterKeyB64
		return nil
	}},
	{old: "cluster.listen", new: "cluster.bind_addr", apply: func(l *legacyConfig, cfg *serverConfig) error {
		cfg.Cluster.BindAddr = l.Cluster.Listen
		return nil
	}},
	{old: "cluster.heartbeat_ms", new: "cluster.heartbeat", apply: func(l *legacyConfig, cfg *serverConfig) error {
		cfg.Cluster.Heartbeat = Duration(time.Duration(l.Cluster.HeartbeatMS) * time.Millisecond)
		return nil
	}},
}

// Load reads the optional file at path, then applies HANGAR_* environment overrides on top of
// the defaults. A missing file is not an error.
func Load(path string) (*LoadedConfig, error) {
	loaded := &LoadedConfig{
		Path:    path,
		cfg:     DefaultServerConfig(),
		sources: map[string]string{},
	}

	if err := loaded.decodeFile(); err != nil {
		return nil, err
	}

	if err := loaded.applyEnv(); err != nil {
		return nil, err
	}

	loaded.warnUnknownEnv()
	loaded.keepOldDefaults()

	return loaded, nil
}

func (l *LoadedConfig) keepOldDefaults() {
	if !metadataExists(l.cfg) {
		return
	}

	for _, d := range keptDefaults {
		if l.source(d.path) != sourceDefault {
			continue
		}

		*d.target(l.cfg) = false
		l.sources[d.path] = sourceOldDefault
		l.Warnings = append(l.Warnings, fmt.Sprintf(
			"the %s stays off: %s now defaults to true, but not for a data directory created by an older release; set %s = true or %s=true to turn it on, or %s = false to silence this warning",
			d.feature, d.path, d.path, configField{path: d.path}.envName(), d.path,
		))
	}
}

func (l *LoadedConfig) decodeFile() error {
	body, err := os.ReadFile(l.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read config %q: %w", l.Path, err)
	}
	l.FileFound = true

	md, err := toml.Decode(string(body), l.cfg)
	if err != nil {
		return fmt.Errorf("parse config %q: %w", l.Path, err)
	}

	for _, f := range configFields {
		if !f.inList && md.IsDefined(f.keyParts()...) {
			l.sources[f.path] = sourceFile
		}
	}

	if err := rejectUnknownKeys(md.Undecoded()); err != nil {
		return fmt.Errorf("config %q: %w", l.Path, err)
	}

	return l.applyDeprecated(body, md)
}

func (l *LoadedConfig) applyDeprecated(body []byte, md toml.MetaData) error {
	var legacy legacyConfig
	var used []deprecation

	for _, d := range deprecations {
		if md.IsDefined(strings.Split(d.old, ".")...) {
			used = append(used, d)
		}
	}
	if len(used) == 0 {
		return nil
	}

	if _, err := toml.Decode(string(body), &legacy); err != nil {
		return fmt.Errorf("parse config %q: %w", l.Path, err)
	}

	for _, d := range used {
		if md.IsDefined(strings.Split(d.new, ".")...) {
			return fmt.Errorf("config %q sets both %s and its deprecated name %s: keep only %s", l.Path, d.new, d.old, d.new)
		}

		if err := d.apply(&legacy, l.cfg); err != nil {
			return fmt.Errorf("config %q: %w", l.Path, err)
		}
		l.sources[d.new] = fmt.Sprintf("file (deprecated %s)", d.old)
		l.Warnings = append(l.Warnings, fmt.Sprintf("%s is deprecated and will be removed in the next release: use %s", d.old, d.new))
	}

	return nil
}

func rejectUnknownKeys(undecoded []toml.Key) error {
	var problems []string
	unknown := map[string]bool{}

	for _, key := range undecoded {
		path := key.String()
		if isDeprecatedKey(path) {
			continue
		}

		parent := strings.Join(key[:len(key)-1], ".")
		unknown[path] = true
		if unknown[parent] {
			continue
		}

		problem := fmt.Sprintf("unknown key %q", path)
		if suggestion := closestKey(path, knownKeyPaths()); suggestion != "" {
			problem += fmt.Sprintf(" (did you mean %q?)", suggestion)
		}
		problems = append(problems, problem)
	}

	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, "; "))
}

func isDeprecatedKey(path string) bool {
	for _, d := range deprecations {
		if path == d.old || strings.HasPrefix(d.old, path+".") {
			return true
		}
	}
	return false
}

func knownKeyPaths() []string {
	paths := make([]string, 0, len(configFields))
	for _, f := range configFields {
		paths = append(paths, f.path)
	}
	return paths
}

func (l *LoadedConfig) applyEnv() error {
	for _, f := range configFields {
		if !f.envSettable() {
			continue
		}

		name, raw, found, err := lookupFieldEnv(f)
		if err != nil {
			return err
		}
		if !found {
			continue
		}

		if err := setFromString(f.value(l.cfg), raw); err != nil {
			return fmt.Errorf("%s (%s): %w", name, f.path, err)
		}

		if l.sources[f.path] == sourceFile {
			l.Warnings = append(l.Warnings, fmt.Sprintf("%s overrides %s from the config file", name, f.path))
		}
		l.sources[f.path] = "env " + name
	}

	return nil
}

func fieldEnvNames(f configField) []string {
	names := append([]string{f.envName()}, envAliases[f.path]...)
	if !f.secret {
		return names
	}

	for _, name := range slices.Clone(names) {
		names = append(names, name+envFileSuffix)
	}
	return names
}

func lookupFieldEnv(f configField) (name, value string, found bool, err error) {
	var set []string
	for _, candidate := range fieldEnvNames(f) {
		if os.Getenv(candidate) != "" {
			set = append(set, candidate)
		}
	}

	switch len(set) {
	case 0:
		return "", "", false, nil
	case 1:
	default:
		return "", "", false, fmt.Errorf("%s are all set for %s: set only one", strings.Join(set, ", "), f.path)
	}

	name = set[0]
	if !strings.HasSuffix(name, envFileSuffix) {
		return name, os.Getenv(name), true, nil
	}

	secretPath := os.Getenv(name)
	content, err := os.ReadFile(secretPath)
	if err != nil {
		return "", "", false, fmt.Errorf("%s: read %s: %w", name, secretPath, err)
	}
	return name, strings.TrimSpace(string(content)), true, nil
}

func (l *LoadedConfig) warnUnknownEnv() {
	known := slices.Clone(clientEnvVariables)
	for _, f := range configFields {
		if f.envSettable() {
			known = append(known, fieldEnvNames(f)...)
		}
	}

	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(name, envPrefix) || slices.Contains(known, name) {
			continue
		}

		warning := fmt.Sprintf("environment variable %s is not a Hangar setting and is ignored", name)
		if suggestion := closestKey(name, known); suggestion != "" {
			warning += fmt.Sprintf(" (did you mean %s?)", suggestion)
		}
		l.Warnings = append(l.Warnings, warning)
	}
}

func (l *LoadedConfig) source(path string) string {
	if s, ok := l.sources[path]; ok {
		return s
	}
	return sourceDefault
}

func (l *LoadedConfig) DataDirectory() string {
	return l.cfg.DataDirectory
}

// MetadataCopies is storage.metadata_copies with its default applied for the configured drives.
func (l *LoadedConfig) MetadataCopies() int {
	n := len(l.cfg.Storage.Drives)
	if n < minDriveSetSize {
		return 0
	}
	if l.cfg.Storage.MetadataCopies == 0 {
		return min(defaultMetadataCopies, n)
	}
	return l.cfg.Storage.MetadataCopies
}

// Drives lists storage.drives as written in the configuration.
func (l *LoadedConfig) Drives() []string {
	return slices.Clone(l.cfg.Storage.Drives)
}
