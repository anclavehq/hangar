package config

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
)

const envPrefix = "HANGAR_"

type configField struct {
	path   string
	index  []int
	secret bool
	table  bool
	inList bool
}

var (
	durationType = reflect.TypeFor[Duration]()
	configFields = collectFields(reflect.TypeFor[serverConfig](), "", nil, false)
)

func collectFields(t reflect.Type, prefix string, index []int, inList bool) []configField {
	var fields []configField

	for i := range t.NumField() {
		sf := t.Field(i)
		name, _, _ := strings.Cut(sf.Tag.Get("toml"), ",")
		if name == "" || name == "-" {
			continue
		}

		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		fieldIndex := append(append([]int(nil), index...), i)

		switch {
		case sf.Type.Kind() == reflect.Struct:
			fields = append(fields, configField{path: path, index: fieldIndex, table: true, inList: inList})
			fields = append(fields, collectFields(sf.Type, path, fieldIndex, inList)...)
		case sf.Type.Kind() == reflect.Slice && sf.Type.Elem().Kind() == reflect.Struct:
			fields = append(fields, configField{path: path, index: fieldIndex, table: true, inList: inList})
			fields = append(fields, collectFields(sf.Type.Elem(), path, nil, true)...)
		default:
			fields = append(fields, configField{path: path, index: fieldIndex, secret: sf.Tag.Get("secret") == "true", inList: inList})
		}
	}

	return fields
}

func (f configField) keyParts() []string {
	return strings.Split(f.path, ".")
}

func (f configField) envName() string {
	return envPrefix + strings.ToUpper(strings.ReplaceAll(f.path, ".", "_"))
}

func (f configField) envSettable() bool {
	return !f.table && !f.inList
}

func (f configField) value(cfg *serverConfig) reflect.Value {
	return reflect.ValueOf(cfg).Elem().FieldByIndex(f.index)
}

func setFromString(v reflect.Value, raw string) error {
	if v.Type() == durationType {
		d, err := parseDuration(raw)
		if err != nil {
			return err
		}
		v.SetInt(int64(d))
		return nil
	}

	switch v.Kind() {
	case reflect.String:
		v.SetString(raw)
	case reflect.Bool:
		b, err := parseBool(raw)
		if err != nil {
			return err
		}
		v.SetBool(b)
	case reflect.Int, reflect.Int64:
		n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || v.OverflowInt(n) {
			return fmt.Errorf("%q is not an integer", raw)
		}
		v.SetInt(n)
	case reflect.Slice:
		if v.Type().Elem().Kind() != reflect.String {
			return fmt.Errorf("unsupported field type %s", v.Type())
		}
		v.Set(reflect.ValueOf(splitList(raw)))
	default:
		return fmt.Errorf("unsupported field type %s", v.Type())
	}

	return nil
}

func parseBool(raw string) (bool, error) {
	b, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return false, fmt.Errorf("%q is not a boolean: use true or false", raw)
	}
	return b, nil
}

func splitList(raw string) []string {
	items := []string{}
	for item := range strings.SplitSeq(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

func closestKey(key string, candidates []string) string {
	for _, candidate := range candidates {
		if strings.HasPrefix(candidate, key) {
			return candidate
		}
	}

	best, bestDistance := "", math.MaxInt
	for _, candidate := range candidates {
		if d := editDistance(key, candidate); d < bestDistance {
			best, bestDistance = candidate, d
		}
	}

	if bestDistance > max(2, len(key)/3) {
		return ""
	}
	return best
}

func editDistance(a, b string) int {
	previous := make([]int, len(b)+1)
	current := make([]int, len(b)+1)
	for j := range previous {
		previous[j] = j
	}

	for i := 1; i <= len(a); i++ {
		current[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			current[j] = min(previous[j]+1, current[j-1]+1, previous[j-1]+cost)
		}
		previous, current = current, previous
	}

	return previous[len(b)]
}
