package inspect

import (
	"cmp"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// PrintEnv writes cfg as the environment variables that would load it under
// envPrefix — `export APP_DB_HOST='db.internal'` — one per key, named as the
// loader reads them: a list of scalars joined with its sep (commas by
// default), a map entry by its key. A key no variable sets alone is written as
// a comment saying so: a list element of a struct, a map key the variable
// naming cannot spell, a list its separator cannot represent, an empty string
// or list, since an empty variable is not set, a float that is not finite, a
// name another key would also read — under envPrefix or, with
// [WithFallbackEnvPrefixes], under any prefix the load reads. A sensitive
// value is never exported; its line is commented out with no value. Neither is
// a value that holds a credential, such as a URL with a password: its line is
// commented out with the credential replaced. [WithWriter] and
// WithFallbackEnvPrefixes apply; WithFormat does not.
func PrintEnv(cfg any, envPrefix string, opts ...PrintOption) error {
	po := defaultPrintOptions()
	for _, opt := range opts {
		opt(&po)
	}
	prefixes := po.envPrefixes(envPrefix)
	if len(prefixes) == 0 {
		err := errors.New("config: PrintEnv needs an environment prefix")
		return err
	}
	t := reflect.TypeOf(cfg)
	if t == nil {
		err := errors.New("config: PrintEnv needs a config")
		return err
	}
	t = schema.DerefType(t)
	root, err := schema.Root(t)
	if err != nil {
		return err
	}
	e := &envWriter{ew: &errWriter{w: po.writer}, root: root, schema: schema.NewEnv(schema.VariableFields(t), prefixes), prefix: prefixes[0]}
	w := &valueTree{visiting: map[schema.Visit]bool{}}
	n := w.root(cfg)
	if w.err != nil {
		return w.err
	}
	e.mapping(nil, root, n)
	return e.ew.err
}

type envWriter struct {
	ew     *errWriter
	root   *schema.Node
	schema schema.Env
	prefix string // the prefix variables are written under
}

// mapping writes the keys of struct or map node n, laid out from schema node s.
func (e *envWriter) mapping(p keypath.Path, s *schema.Node, n *outNode) {
	for _, entry := range n.entries {
		switch s.Kind {
		case schema.NodeBranch:
			f := s.ByKey[entry.key]
			if f == nil {
				continue
			}
			e.value(p.Field(entry.key), f.Node, entry.node)
		case schema.NodeMap:
			e.value(p.Key(entry.key), s.Elem, entry.node)
		}
	}
}

func (e *envWriter) value(p keypath.Path, s *schema.Node, n *outNode) {
	switch {
	case n.kind == outNull:
		e.ew.printf("# %s is null; no variable sets that\n", p)
	case n.kind == outList && len(n.items) == 0 && !e.jsonField(p):
		e.ew.printf("# %s is empty; no variable sets that\n", p)
	case n.redacted:
		e.withheld(p, n.scalarText())
	case (n.kind == outList || n.kind == outMap && s.Kind != schema.NodeBranch) && e.jsonField(p):
		if holdsRedacted(n) {
			e.ew.printf("# %s holds sensitive values and is not shown\n", p)
			return
		}
		b, err := json.Marshal(n.plain())
		if err != nil {
			e.ew.printf("# %s: no JSON represents it; set it in a config file\n", p)
			return
		}
		e.export(p, string(b))
	case n.kind == outMap && (s.Kind == schema.NodeBranch || s.Kind == schema.NodeMap):
		e.mapping(p, s, n)
	case n.kind == outList && s.Kind == schema.NodeList && s.Elem.Kind != schema.NodeBranch && holdsRedacted(n):
		e.ew.printf("# %s holds sensitive values and is not shown\n", p)
	case n.kind == outList && s.Kind == schema.NodeList && s.Elem.Kind != schema.NodeBranch && scalarItems(n):
		sep := ","
		c, _, err := e.root.WalkTo(schema.Cursor{}, p)
		if err == nil {
			tagged, ok := c.Owner.Tag.Lookup("sep")
			if ok {
				sep = tagged
			}
		}
		items := make([]string, len(n.items))
		for i, item := range n.items {
			items[i] = item.scalarText()
			// Splitting trims elements and drops empty ones (ListElements), so
			// such an element would not survive the variable.
			matched := !item.settable() || sep != "none" && (strings.Contains(items[i], sep) || strings.TrimSpace(items[i]) != items[i]) ||
				sep == "none" && len(n.items) > 1
			if matched {
				e.ew.printf("# %s: its list cannot be represented by a variable; set it in a config file\n", p)
				return
			}
		}
		if sep == "none" {
			sep = ""
		}
		e.export(p, strings.Join(items, sep))
	case n.kind == outScalar && !n.settable():
		text := cmp.Or(n.scalarText(), "empty")
		e.ew.printf("# %s is %s; no variable sets that\n", p, text)
	case n.kind == outScalar:
		e.export(p, n.scalarText())
	default:
		e.ew.printf("# %s: no variable sets it; set it in a config file\n", p)
	}
}

// withheld writes a value redacted to text as comments: a sensitive one
// without its value, and one that only holds a credential, such as a URL with
// a password, as what is left of it. Text of several lines is not shown: a
// shell would run what follows the first.
func (e *envWriter) withheld(p keypath.Path, text string) {
	reason, shown := "is sensitive and not shown", ""
	partly := text != redact.Placeholder && !strings.ContainsAny(text, "\n\r")
	if partly {
		reason, shown = "holds a credential, which is not shown", shellQuote(text)
	}
	e.ew.printf("# %s %s\n", p, reason)
	name, ok := e.name(p)
	if ok {
		e.ew.printf("# export %s=%s\n", name, shown)
	}
}

// jsonField reports a format:"json" field at p, whose variable holds JSON.
func (e *envWriter) jsonField(p keypath.Path) bool {
	c, _, err := e.root.WalkTo(schema.Cursor{}, p)
	jsonField := err == nil && len(p) > 0 && p[len(p)-1].Kind == keypath.SegField && schema.JsonFormat(c.Owner.Tag)
	return jsonField
}

func holdsRedacted(n *outNode) bool {
	if n.redacted {
		return true
	}
	for _, e := range n.entries {
		if holdsRedacted(e.node) {
			return true
		}
	}
	containsFunc := slices.ContainsFunc(n.items, holdsRedacted)
	return containsFunc
}

func scalarItems(n *outNode) bool {
	for _, item := range n.items {
		if item.kind != outScalar {
			return false
		}
	}
	return true
}

func (e *envWriter) export(p keypath.Path, value string) {
	name, ok := e.name(p)
	if !ok {
		e.ew.printf("# %s: no variable sets it alone; set it in a config file\n", p)
		return
	}
	e.ew.printf("export %s=%s\n", name, shellQuote(value))
}

// name is the variable under e.prefix that sets key p, when the
// environment layer reads that name as p and nothing else, under any prefix.
func (e *envWriter) name(p keypath.Path) (string, bool) {
	parts := []string{e.prefix}
	for _, s := range p {
		switch s.Kind {
		case keypath.SegField:
			parts = append(parts, strings.ToUpper(s.Name))
		case keypath.SegKey:
			if !envKey(s.Name) {
				return "", false
			}
			parts = append(parts, strings.ToUpper(s.Name))
		default:
			return "", false
		}
	}
	name := strings.Join(parts, "_")
	readings := e.schema.Readings(name)
	matched := len(readings) != 1 || readings[0].Key != p.String()
	if matched {
		return "", false
	}
	return name, true
}

// envKey reports a map key a variable name can spell: the environment layer
// reads entry keys lower-cased, from letters, digits and underscores.
func envKey(k string) bool {
	if k == "" {
		return false
	}
	for _, r := range k {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}
