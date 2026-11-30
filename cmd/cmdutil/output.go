package cmdutil

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

const emptyCell = "-"

// Field is one line of a key/value block.
type Field struct {
	Name  string
	Value string
}

// PrintList prints rows as a table, or v as one JSON array.
func (rt *Runtime) PrintList(v any, headers []string, rows [][]string, empty string) error {
	if rt.JSON() {
		return WriteJSON(rt.Out, v)
	}
	if len(rows) == 0 {
		rt.Notice("%s", empty)
		return nil
	}
	return WriteTable(rt.Out, headers, rows)
}

// PrintFields prints a key/value block, or v as one JSON object.
func (rt *Runtime) PrintFields(v any, fields ...Field) error {
	if rt.JSON() {
		return WriteJSON(rt.Out, v)
	}
	return WriteFields(rt.Out, fields)
}

// PrintObject prints v flattened into key/value lines, or as JSON.
func (rt *Runtime) PrintObject(v any) error {
	if rt.JSON() {
		return WriteJSON(rt.Out, v)
	}
	return WriteObject(rt.Out, v)
}

// PrintDocument prints a JSON document as indented JSON in both formats, so it can be fed back with -f -.
func (rt *Runtime) PrintDocument(raw []byte) error {
	var indented bytes.Buffer
	if err := json.Indent(&indented, raw, "", "  "); err != nil {
		return fmt.Errorf("format JSON document: %w", err)
	}
	indented.WriteByte('\n')

	_, err := rt.Out.Write(indented.Bytes())
	return err
}

// PrintResult acknowledges an action: one sentence in table mode, v in JSON mode.
func (rt *Runtime) PrintResult(v any, format string, args ...any) error {
	if rt.JSON() {
		return WriteJSON(rt.Out, v)
	}
	_, err := fmt.Fprintf(rt.Out, format+"\n", args...)
	return err
}

func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encode JSON output: %w", err)
	}
	return nil
}

func WriteTable(w io.Writer, headers []string, rows [][]string) error {
	tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)

	upper := make([]string, len(headers))
	for i, h := range headers {
		upper[i] = strings.ToUpper(h)
	}
	fmt.Fprintln(tw, strings.Join(upper, "\t"))

	for _, row := range rows {
		cells := make([]string, len(row))
		for i, cell := range row {
			cells[i] = orEmpty(cell)
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}

	return tw.Flush()
}

func WriteFields(w io.Writer, fields []Field) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, f := range fields {
		fmt.Fprintf(tw, "%s:\t%s\n", f.Name, orEmpty(f.Value))
	}
	return tw.Flush()
}

// WriteObject flattens v through its JSON form: nested keys join with dots, list items get an index.
func WriteObject(w io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode output: %w", err)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var generic any
	if err := dec.Decode(&generic); err != nil {
		return fmt.Errorf("decode output: %w", err)
	}

	var fields []Field
	flatten("", generic, &fields)
	if len(fields) == 0 {
		fields = append(fields, Field{Name: "value", Value: emptyCell})
	}
	return WriteFields(w, fields)
}

func flatten(prefix string, v any, out *[]Field) {
	switch typed := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for k := range typed {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			flatten(joinKey(prefix, k), typed[k], out)
		}
	case []any:
		if scalars, ok := scalarList(typed); ok {
			*out = append(*out, Field{Name: prefix, Value: scalars})
			return
		}
		for i, item := range typed {
			flatten(fmt.Sprintf("%s[%d]", prefix, i), item, out)
		}
	case nil:
		*out = append(*out, Field{Name: prefix, Value: emptyCell})
	default:
		*out = append(*out, Field{Name: prefix, Value: fmt.Sprint(typed)})
	}
}

func scalarList(items []any) (string, bool) {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		switch item.(type) {
		case map[string]any, []any:
			return "", false
		default:
			parts = append(parts, fmt.Sprint(item))
		}
	}
	return strings.Join(parts, ", "), true
}

func joinKey(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

func orEmpty(s string) string {
	if s == "" {
		return emptyCell
	}
	return s
}

// Timestamp renders Unix milliseconds as UTC RFC 3339; zero is empty.
func Timestamp(ms int64) string {
	if ms == 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

// Bytes renders a byte count with binary units.
func Bytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}

	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func YesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// List joins values, or returns fallback for an empty list.
func List(values []string, fallback string) string {
	if len(values) == 0 {
		return fallback
	}
	return strings.Join(values, ", ")
}
