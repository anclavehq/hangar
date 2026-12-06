package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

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

// removedKeys maps the names 0.16 still accepted to their replacements. They are no longer read;
// naming the replacement turns the "unknown key" error into a one-line migration.
var removedKeys = map[string]string{
	"garbage_collection.interval_hours": "gc.interval",
	"scrub.interval_hours":              "scrub.interval",
	"lifecycle.interval_hours":          "lifecycle.interval",
	"rate_limit.window_sec":             "rate_limit.window",
	"security.master_key_b64":           "security.master_key",
	"cluster.listen":                    "cluster.bind_addr",
	"cluster.heartbeat_ms":              "cluster.heartbeat",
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

	return nil
}

func rejectUnknownKeys(undecoded []toml.Key) error {
	var problems []string
	unknown := map[string]bool{}

	for _, key := range undecoded {
		path := key.String()
		if isRemovedSection(path) {
			continue
		}

		if replacement, ok := removedKeys[path]; ok {
			problems = append(problems, fmt.Sprintf("key %q was removed: use %q", path, replacement))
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

func isRemovedSection(path string) bool {
	for old := range removedKeys {
		if strings.HasPrefix(old, path+".") {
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

// ClusterNodeID is cluster.node_id, or empty when cluster mode is off.
func (l *LoadedConfig) ClusterNodeID() string {
	if !l.cfg.Cluster.Enabled {
		return ""
	}
	return l.cfg.Cluster.NodeID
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
