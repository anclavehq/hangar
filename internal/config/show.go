package config

import (
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"text/tabwriter"
)

const redacted = `"<redacted>"`

// Render writes the effective configuration as TOML, secrets redacted, each value annotated with
// where it came from.
func (l *LoadedConfig) Render(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	section := ""

	for _, f := range configFields {
		if f.inList || f.table {
			continue
		}

		parent, key := splitPath(f.path)
		if parent != section {
			section = parent
			fmt.Fprintf(tw, "\n[%s]\n", section)
		}

		fmt.Fprintf(tw, "%s = %s\t# %s\n", key, renderValue(f.value(l.cfg), f.secret), l.describeSource(f))
	}

	for _, hook := range l.cfg.Notify.Webhooks {
		fmt.Fprintf(tw, "\n[[notify.webhook]]\nid = %q\nendpoint = %q\nauth_token = %s\nqueue_limit = %d\n",
			hook.ID, hook.Endpoint, renderSecret(hook.AuthToken), hook.QueueLimit)
	}

	for _, provider := range l.cfg.STS.OIDC {
		fmt.Fprintf(tw, "\n[[sts.oidc]]\nname = %q\nissuer = %q\naudiences = %s\njwks_url = %q\nalgorithms = %s\n",
			provider.Name, provider.Issuer, renderList(provider.Audiences), provider.JWKSURL, renderList(provider.Algorithms))
	}

	return tw.Flush()
}

func (l *LoadedConfig) describeSource(f configField) string {
	source := l.source(f.path)
	if !f.secret || !f.value(l.cfg).IsZero() {
		return source
	}

	for _, s := range l.bootstrapSecrets() {
		if s.path == f.path && !s.skip(l.cfg) {
			return source + ", generated on first start into " + filepath.Join(l.SecretsDir(), s.fileName)
		}
	}
	return source
}

func splitPath(path string) (parent, key string) {
	i := strings.LastIndex(path, ".")
	if i < 0 {
		return "", path
	}
	return path[:i], path[i+1:]
}

func renderValue(v reflect.Value, secret bool) string {
	if secret {
		return renderSecret(v.String())
	}

	if v.Type() == durationType {
		return strconv.Quote(Duration(v.Int()).String())
	}

	switch v.Kind() {
	case reflect.String:
		return strconv.Quote(v.String())
	case reflect.Slice:
		return renderList(v.Interface().([]string))
	default:
		return fmt.Sprint(v.Interface())
	}
}

func renderList(items []string) string {
	quoted := make([]string, len(items))
	for i, item := range items {
		quoted[i] = strconv.Quote(item)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func renderSecret(value string) string {
	if value == "" {
		return `""`
	}
	return redacted
}
