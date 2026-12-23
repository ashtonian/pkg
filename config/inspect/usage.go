package inspect

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/defaults"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"

	"github.com/ashtonian/pkg/config"
)

// UsageEntry is one key an operator can set, with safe printable metadata.
// Field retains the original tags for custom generators and is omitted from JSON.
type UsageEntry struct {
	EnvVars     []string      `json:"env_vars,omitempty"`
	Allowed     []string      `json:"allowed,omitempty"`
	Bounds      []UsageBounds `json:"bounds,omitempty"`
	Deprecated  []string      `json:"deprecated,omitempty"`
	Withheld    bool          `json:"withheld,omitempty"`
	Reload      string        `json:"reload"`
	Field       config.Field  `json:"-"`
	Key         string        `json:"key"`
	Env         string        `json:"env,omitempty"`      // the variable under the first prefix
	AlsoEnv     []string      `json:"also_env,omitempty"` // the rest of EnvVars: under broader prefixes, then an env tag's
	JSON        bool          `json:"json,omitempty"`     // a variable sets it as JSON
	Type        string        `json:"type"`
	Default     string        `json:"default,omitempty"`
	Example     string        `json:"example,omitempty"`
	Required    bool          `json:"required,omitempty"`
	Sensitive   bool          `json:"sensitive,omitempty"`
	Description string        `json:"description,omitempty"`
	// pattern marks a map entry or list element: Key holds [*], and Env a
	// <KEY> placeholder or nothing.
	pattern    bool
	hasDefault bool
}

type usageRow = UsageEntry

// Usage returns the catalog rendered by PrintUsage, in declaration order,
// naming each key's variables under envPrefixes as [config.WithEnvPrefixes] takes
// them: Env is the one under the first prefix, AlsoEnv the rest in
// precedence order, and EnvVars all of them. Defaults that are sensitive or
// could contain secrets are empty and Withheld is true. Allowed follows
// JSONSchema's enum and withholding rules. Collection entries use [*]
// patterns and environment placeholders where supported. A type a load
// refuses for its tags — a malformed default, a misspelt tag key — returns
// the same [config.ErrSchema].
func Usage[T any](envPrefixes ...string) ([]UsageEntry, error) {
	root, err := schema.Root(reflect.TypeFor[T]())
	if err != nil {
		return nil, err
	}
	// Defaults are decoded only when a Defaulter sets some: a row a tag
	// alone defaults shows the tag as written.
	inCode := schemaSetsDefaults(root, map[*schema.Node]bool{})
	var declared declaredDefaults
	if inCode {
		declared, err = readDefaults(root.Type)
		if err != nil {
			return nil, err
		}
	}
	rows, err := usageRows(root, schema.EnvPrefixList(envPrefixes), declared)
	if err != nil || !inCode {
		return rows, err
	}
	elements := map[reflect.Type]declaredDefaults{}
	for i := range rows {
		r := &rows[i]
		path, err := keypath.Parse(r.Key)
		if err != nil {
			return nil, err
		}
		d, rel, err := defaultsAt(root, declared, path, elements)
		if err != nil {
			return nil, err
		}
		if !d.fromCode(rel) {
			continue
		}
		if !d.has(rel) {
			r.Default, r.hasDefault, r.Withheld = "", false, false
			continue
		}
		r.hasDefault = true
		if r.Sensitive || schema.MayHoldSensitive(r.Field.Type, map[reflect.Type]bool{}) {
			r.Default, r.Withheld = "", true
			continue
		}
		r.Default, r.Withheld, err = defaultText(d.field(d.root, rel))
		if err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// schemaSetsDefaults reports whether a Defaulter sets a default anywhere
// in n: in the root's sections or in a collection's element type.
func schemaSetsDefaults(n *schema.Node, seen map[*schema.Node]bool) bool {
	if n == nil || seen[n] {
		return false
	}
	seen[n] = true
	switch n.Kind {
	case schema.NodeBranch:
		if defaults.SetsDefaults(n.Type) {
			return true
		}
		for _, f := range n.Fields {
			if schemaSetsDefaults(f.Node, seen) {
				return true
			}
		}
	case schema.NodeMap, schema.NodeList:
		ok := schemaSetsDefaults(n.Elem, seen)
		return ok
	}
	return false
}

// defaultsAt is the defaults that path, a key or a [*] pattern, takes its
// default from, and path relative to them: root's, or below a [*] those of
// the element type, read once into elements.
func defaultsAt(root *schema.Node, declared declaredDefaults, path keypath.Path, elements map[reflect.Type]declaredDefaults) (declaredDefaults, keypath.Path, error) {
	d, rel, n := declared, path, root
	for i, s := range path {
		if n == nil {
			break
		}
		switch {
		case s.Kind == keypath.SegAny && n.Elem != nil:
			n = n.Elem
			if n.Kind != schema.NodeBranch {
				return declaredDefaults{}, nil, nil
			}
			_, ok := elements[n.Type]
			if !ok {
				read, err := readDefaults(n.Type)
				if err != nil {
					return declaredDefaults{}, nil, err
				}
				elements[n.Type] = read
			}
			d, rel = elements[n.Type], path[i+1:]
		case n.Kind == schema.NodeBranch:
			f := n.ByKey[s.Name]
			if f == nil {
				return d, rel, nil
			}
			n = f.Node
		default:
			n = n.Elem
		}
	}
	return d, rel, nil
}

// PrintUsage writes every key of T an operator can set: its path, the
// environment variables that set it under envPrefix and the
// [WithFallbackEnvPrefixes] prefixes in precedence order (none when there is
// no prefix), its type, its `default` tag, whether `validate:"required"`
// makes it mandatory, and its `desc` tag. A map or list one variable can set whole,
// or one with a default, has a row of its own. A map's entries are one row
// per element field, keyed by the pattern features[*].limit with a <KEY>
// placeholder in the variable, and a slice of structs' elements one row per
// element field, items[*].port, with no variable. Tables mark withheld defaults
// as [REDACTED]; JSON omits default and sets withheld (see [config.Field.PrintableDefault]).
//
// [WithFormat] selects a table (the default), JSON (an array of objects),
// FormatMarkdown (an escaped Markdown table, with a Bounds column of the
// allowed values and translated bounds), or
// FormatEnv: a template of `export NAME='default'` lines under the first
// prefix, with a key that has no default, a sensitive key and a map entry
// written as a commented-out line; FormatEnv needs an envPrefix. The table
// and Markdown have a Reload column when some key's reload class is not
// restart; with every key restarting, the column would say nothing.
// [WithWriter], [WithSortByName], WithFallbackEnvPrefixes and, for the table
// and Markdown, [WithUsageColumn] apply; descriptions are always included.
func PrintUsage[T any](envPrefix string, opts ...PrintOption) error {
	po := defaultPrintOptions()
	for _, opt := range opts {
		opt(&po)
	}
	prefixes := po.envPrefixes(envPrefix)
	rows, err := Usage[T](prefixes...)
	if err != nil {
		return err
	}
	withEnv := len(prefixes) > 0
	if po.sortByName {
		slices.SortStableFunc(rows, func(a, b usageRow) int {
			n := cmp.Compare(a.Key, b.Key)
			return n
		})
	}
	s := po.formatOr(FormatTable)
	switch s {
	case FormatTable:
		err = printUsageTable(po.writer, rows, withEnv, po.usageColumns)
		return err
	case FormatJSON:
		enc := json.NewEncoder(po.writer)
		enc.SetIndent("", "  ")
		err = enc.Encode(rows)
		return err
	case FormatMarkdown:
		err = printUsageMarkdown(po.writer, rows, withEnv, po.usageColumns)
		return err
	case FormatEnv:
		if !withEnv {
			err = errors.New("config: usage in FormatEnv needs an environment prefix")
			return err
		}
		err = printUsageEnv(po.writer, rows)
		return err
	default:
		err = fmt.Errorf("config: unknown print format %q (want %q, %q, %q or %q)",
			po.format, FormatTable, FormatJSON, FormatMarkdown, FormatEnv)
		return err
	}
}

// usageRows describes every key of root, a map's entries through its
// element: a sensitive map covers all of them.
func usageRows(root *schema.Node, prefixes []string, declared declaredDefaults) ([]UsageEntry, error) {
	var rows []UsageEntry
	var resultErr error
	add := func(f schema.Field, key string, env schema.EnvNames, pattern bool) {
		if resultErr != nil {
			return
		}
		row, err := usageRowOf(f, key, env)
		if err != nil {
			resultErr = err
			return
		}
		row.pattern = pattern
		rows = append(rows, row)
	}
	walking := map[*schema.Node]bool{}
	var walk func(*schema.Node, schema.Cursor, schema.EnvNames, bool)
	walk = func(n *schema.Node, c schema.Cursor, env schema.EnvNames, pattern bool) {
		if resultErr != nil || walking[n] {
			return
		}
		walking[n] = true
		defer delete(walking, n)
		switch n.Kind {
		case schema.NodeBranch:
			for _, f := range n.Fields {
				next := c.IntoField(f)
				fieldEnv := env.Field(f.Key)
				if f.Node.Kind == schema.NodeBranch && schema.JsonFormat(f.StructField.Tag) {
					add(next.Owner, next.Path.String(), fieldEnv, pattern)
				}
				walk(f.Node, next, fieldEnv, pattern)
			}
		case schema.NodeMap, schema.NodeList:
			_, has := c.Owner.Tag.Lookup("default")
			expand := n.Kind == schema.NodeMap || n.Elem.Kind == schema.NodeBranch || n.Elem.Kind == schema.NodeMap || n.Elem.Kind == schema.NodeList
			if has || declared.has(c.Path) || schema.VariableSetsField(c.Owner.Tag, c.Owner.Type) || !expand {
				add(c.Owner, c.Path.String(), env, pattern)
			}
			if !expand {
				return
			}
			var elemEnv schema.EnvNames // a list element has no variable
			if n.Kind == schema.NodeMap {
				elemEnv = env.Entries(n.Type)
			}
			next := c.IntoEntry(keypath.Segment{Kind: keypath.SegAny}, n.Type.Elem())
			if n.Elem.Kind != schema.NodeBranch {
				next.Owner.Tag = reflect.StructTag(fmt.Sprintf("desc:%q", c.Owner.Tag.Get("desc")))
			}
			walk(n.Elem, next, elemEnv, true)
		default:
			add(c.Owner, c.Path.String(), env, pattern)
		}
	}
	walk(root, schema.Cursor{}, schema.RootEnvNames(prefixes), false)
	return rows, resultErr
}

// usageRowOf describes f, shown as key, at env.
func usageRowOf(f schema.Field, key string, env schema.EnvNames) (usageRow, error) {
	row := usageRow{
		Key:         key,
		Type:        gowalker.TypeText(f.Type),
		Required:    requiredBeforeOmission(f.Tag.Get("validate")),
		Sensitive:   f.Sensitive,
		Description: f.Tag.Get("desc"),
		Field:       config.Field(schema.CloneField(f)), Reload: f.Reload, Deprecated: schema.AliasNames(f.Tag),
	}
	var err error
	row.Allowed, row.Bounds, err = usageConstraints(f)
	if err != nil {
		return usageRow{}, err
	}
	names := env.Set(f.Tag, f.Type)
	if len(names) > 0 {
		row.EnvVars, row.Env = names, names[0]
		if len(names) > 1 {
			row.AlsoEnv = slices.Clone(names[1:])
		}
	}
	row.JSON = schema.JsonFormat(f.Tag)
	ex, ok := f.PrintableExample()
	if ok {
		row.Example = ex
	}
	def, has := f.Tag.Lookup("default")
	row.hasDefault = has
	if has {
		row.Default = def
		_, printable := f.PrintableDefault()
		if !printable {
			row.Default = ""
			row.Withheld = true
		}
	}
	return row, nil
}

// usageColumn is one column of a usage table: its heading and each row's
// cell.
type usageColumn struct {
	title string
	value func(UsageEntry) string
}

// usageColumns are the columns of a usage table or Markdown table, in order:
// the key, the variables when there is a prefix, the caller's columns, the
// type, the default, Bounds in Markdown, the reload class when a row's is not
// restart, and the description.
func usageColumns(rows []UsageEntry, withEnv, markdown bool, extra []usageColumn) []usageColumn {
	cols := []usageColumn{{"Key", func(r UsageEntry) string { return r.Key }}}
	if withEnv {
		env := usageColumn{"Env", usageEnvText}
		if markdown {
			env = usageColumn{"Environment", func(r UsageEntry) string {
				joined := strings.Join(r.EnvVars, ", ")
				return joined
			}}
		}
		cols = append(cols, env)
	}
	cols = append(cols, extra...)
	cols = append(cols, usageColumn{"Type", func(r UsageEntry) string { return r.Type }})
	if markdown {
		cols = append(cols,
			usageColumn{"Default", usageMarkdownDefault},
			usageColumn{"Bounds", usageConstraintText})
	} else {
		cols = append(cols, usageColumn{"Default", usageTableDefault})
	}
	if slices.ContainsFunc(rows, func(r UsageEntry) bool {
		ok := r.Reload != config.ReloadRestart
		return ok
	}) {
		cols = append(cols, usageColumn{"Reload", func(r UsageEntry) string { return r.Reload }})
	}
	cols = append(cols, usageColumn{"Description", func(r UsageEntry) string { return r.Description }})
	return cols
}

func usageEnvText(r UsageEntry) string {
	text := strings.Join(r.EnvVars, ", ")
	if r.JSON && r.Env != "" {
		text += " (JSON)"
	}
	return text
}

func usageTableDefault(r UsageEntry) string {
	text := r.Default
	if r.Withheld {
		text = redact.Placeholder
	}
	if !r.hasDefault && r.Required {
		text = "(required)"
	}
	if !r.hasDefault && r.Example != "" {
		text = strings.TrimSpace(text + " e.g. " + r.Example)
	}
	return text
}

func usageMarkdownDefault(r UsageEntry) string {
	switch {
	case r.Withheld:
		return redact.Placeholder
	case !r.hasDefault && r.Required:
		return "(required)"
	}
	return r.Default
}

// usageConstraintText is a row's allowed values, then its bounds.
func usageConstraintText(r UsageEntry) string {
	var parts []string
	if len(r.Allowed) > 0 {
		parts = append(parts, "one of "+strings.Join(r.Allowed, ", "))
	}
	bounds := usageBoundsText(r.Bounds)
	if bounds != "" {
		parts = append(parts, bounds)
	}
	constraintText := strings.Join(parts, "; ")
	return constraintText
}

// printUsageTable writes rows as space-aligned columns under upper-case
// headings, the last column unpadded.
func printUsageTable(w io.Writer, rows []usageRow, withEnv bool, extra []usageColumn) error {
	cols := usageColumns(rows, withEnv, false, extra)
	cells := make([][]string, len(rows)+1)
	widths := make([]int, len(cols))
	for i, c := range cols {
		heading := strings.ToUpper(c.title)
		cells[0] = append(cells[0], heading)
		widths[i] = len(heading)
	}
	for r, row := range rows {
		for i, c := range cols {
			text := c.value(row)
			cells[r+1] = append(cells[r+1], text)
			widths[i] = max(widths[i], len(text))
		}
	}
	ew := &errWriter{w: w}
	for _, line := range cells {
		var b strings.Builder
		for i, text := range line {
			if i == len(line)-1 {
				b.WriteString(text)
				break
			}
			fmt.Fprintf(&b, "%-*s  ", widths[i], text)
		}
		ew.printf("%s\n", strings.TrimRight(b.String(), " "))
	}
	return ew.err
}

func printUsageEnv(w io.Writer, rows []usageRow) error {
	ew := &errWriter{w: w}
	for i, r := range rows {
		if i > 0 {
			ew.printf("\n")
		}
		if r.Description != "" {
			ew.printf("# %s\n", strings.ReplaceAll(r.Description, "\n", " "))
		}
		note := r.Key + " (" + r.Type + ")"
		if r.Required {
			note += ", required"
		}
		if r.JSON {
			note += ", JSON"
		}
		ew.printf("# %s\n", note)
		if r.Env == "" {
			ew.printf("# set in a config file\n")
			continue
		}
		if r.pattern || r.Sensitive || r.Withheld || !r.hasDefault {
			example := ""
			if r.Example != "" {
				example = shellQuote(r.Example)
			}
			ew.printf("# %s\n", strings.ReplaceAll("export "+r.Env+"="+example, "\n", "\n# "))
			continue
		}
		ew.printf("export %s=%s\n", r.Env, shellQuote(r.Default))
	}
	return ew.err
}

func printUsageMarkdown(w io.Writer, rows []UsageEntry, withEnv bool, extra []usageColumn) error {
	cols := usageColumns(rows, withEnv, true, extra)
	ew := &errWriter{w: w}
	titles := make([]string, len(cols))
	rules := make([]string, len(cols))
	for i, c := range cols {
		titles[i], rules[i] = markdownCell(c.title), "---"
	}
	ew.printf("| %s |\n| %s |\n", strings.Join(titles, " | "), strings.Join(rules, " | "))
	for _, r := range rows {
		cells := make([]string, len(cols))
		for i, c := range cols {
			cells[i] = markdownCell(c.value(r))
		}
		ew.printf("| %s |\n", strings.Join(cells, " | "))
	}
	return ew.err
}

func markdownCell(text string) string {
	cell := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\\", "\\\\", "|", "\\|", "`", "\\`", "\r\n", "<br>", "\r", "<br>", "\n", "<br>").Replace(text)
	return cell
}
