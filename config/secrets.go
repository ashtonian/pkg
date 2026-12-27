package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
	"github.com/go-viper/mapstructure/v2"
)

// ErrSecretNotFound is what a [SecretsFrom] fetch function wraps when the
// store has no secret under the ref, so an optional secret can be left unset.
var ErrSecretNotFound = errors.New("secret not found")

// SecretsFrom returns a [SecretPopulator] that sets every field tagged
// secret:"<ref>" to what fetch returns for ref, decoded into the field's type
// as a source value is decoded — a string, an int, a duration:
//
//	type DBConfig struct {
//	    Host     string `config:"host" default:"localhost"`
//	    Password string `config:"password" secret:"prod/db#password"`
//	    User     string `config:"user" secret:"prod/db#username"`
//	    APIKey   string `config:"api_key" secret:"prod/api-key,optional"`
//	}
//
//	sm := secretsmanager.NewFromConfig(awsCfg)
//	cfg, err := config.Load[AppConfig](ctx, config.WithSecretPopulator(config.SecretsFrom(
//	    func(ctx context.Context, ref string) (string, error) {
//	        out, err := sm.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: &ref})
//	        var missing *types.ResourceNotFoundException
//	        if errors.As(err, &missing) {
//	            return "", fmt.Errorf("%w: %s", config.ErrSecretNotFound, ref)
//	        }
//	        if err != nil {
//	            return "", err
//	        }
//	        return aws.ToString(out.SecretString), nil
//	    })))
//
// A tag is ref[#field][,optional]. With #field the secret is a JSON object and
// the field takes that member — a store that keeps a database's username and
// password in one secret is fetched once for both. With ,optional a fetch
// error wrapping [ErrSecretNotFound], or a missing member, leaves the field
// as the sources set it, so a development file can supply what production
// keeps in the store. A tag of "-" names no secret.
//
// The fetched value replaces whatever the sources set. fetch runs once per
// ref per load, with the load's context, in declaration order. Any other
// failure fails the load with [ErrSecretProvider], naming the key and the ref
// and wrapping fetch's error; a value that does not decode into its field is
// reported by type, never quoted. A field tagged secret is sensitive in
// every output, like sensitive:"true". A field behind a nil pointer — a
// section no source configured — is left alone. A secret tag inside a map or
// list cannot name one ref for every entry, and fails the load.
func SecretsFrom(fetch func(ctx context.Context, ref string) (string, error)) SecretPopulator {
	secretsFrom := func(ctx context.Context, target any) error {
		v := reflect.ValueOf(target)
		matched := v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct
		if matched {
			err := fmt.Errorf("config: SecretsFrom needs a pointer to a config struct, got %s", gowalker.TypeText(reflect.TypeOf(target)))
			return err
		}
		root, err := schema.Root(v.Elem().Type())
		if err != nil {
			return err
		}
		s := &secretSetter{fetch: fetch, fetched: map[string]fetchedSecret{}}
		s.branch(ctx, nil, root, v.Elem())
		return s.err
	}
	return secretsFrom
}

type secretSetter struct {
	fetch   func(ctx context.Context, ref string) (string, error)
	fetched map[string]fetchedSecret
	err     error
}

// fetchedSecret is one ref's fetch: its value, or that the store has none,
// and its JSON members once a #field asked for them.
type fetchedSecret struct {
	value    string
	notFound bool
	members  map[string]any
}

// secretTag is a parsed secret:"ref[#field][,optional]" tag.
type secretTag struct {
	ref, field string
	optional   bool
}

func parseSecretTag(tag string) (secretTag, bool) {
	if tag == "" || tag == "-" {
		return secretTag{}, false
	}
	spec, opts, _ := strings.Cut(tag, ",")
	t := secretTag{optional: strings.TrimSpace(opts) == "optional"}
	t.ref, t.field, _ = strings.Cut(spec, "#")
	return t, true
}

// String is the secret the tag names, as the tag writes it.
func (t secretTag) String() string {
	if t.field == "" {
		return t.ref
	}
	name := t.ref + "#" + t.field
	return name
}

// checkSecretsPopulated refuses a config type with a secret tag that isn't
// ,optional, for a load with no populator: its field would hold what the
// sources set, usually nothing. It reads the type and not the loaded value,
// so a section no source configured yet is refused at boot rather than by the
// reload that adds it.
func checkSecretsPopulated(root *schema.Node) error {
	var required []string
	err := eachSecret(nil, root, map[*schema.Node]bool{}, func(key keypath.Path, tag secretTag) {
		if !tag.optional {
			required = append(required, fmt.Sprintf("%s: secret %q", key, tag))
		}
	})
	if err != nil {
		return err
	}
	if len(required) == 0 {
		return nil
	}
	slices.Sort(required)
	advice := "has no populator; add WithSecretPopulator, or mark the tag ,optional to take the value from the sources"
	if len(required) > 1 {
		advice = "have no populator; add WithSecretPopulator, or mark the tags ,optional to take the values from the sources"
	}
	err = fmt.Errorf("%s %s", strings.Join(required, ", "), advice)
	return err
}

// eachSecret calls visit for each secret tag beneath n, at key p. A type's
// nodes are shared between the fields that hold it, so within has only the
// ones around n, which end a recursive type.
func eachSecret(p keypath.Path, n *schema.Node, within map[*schema.Node]bool, visit func(keypath.Path, secretTag)) error {
	if n == nil || within[n] {
		return nil
	}
	within[n] = true
	defer delete(within, n)
	if n.Kind == schema.NodeMap || n.Kind == schema.NodeList {
		err := eachSecret(p.Any(), n.Elem, within, visit)
		return err
	}
	for _, f := range n.Fields {
		key := p.Field(f.Key)
		tag, ok := parseSecretTag(f.StructField.Tag.Get("secret"))
		if ok {
			visit(key, tag)
			continue
		}
		err := eachSecret(key, f.Node, within, visit)
		if err != nil {
			return err
		}
	}
	if n.Remain == nil {
		return nil
	}
	err := eachCollectedSecret(p, n.Remain, within, visit)
	return err
}

// eachCollectedSecret is eachSecret for r, the remain field of the branch at
// key p: its own tag, or those in the entries it collects.
func eachCollectedSecret(p keypath.Path, r *schema.RemainField, within map[*schema.Node]bool, visit func(keypath.Path, secretTag)) error {
	tag, ok := parseSecretTag(r.StructField.Tag.Get("secret"))
	if ok {
		visit(p.Any(), tag)
		return nil
	}
	collected, err := r.Node(schema.MetadataOf)
	if err != nil {
		return err
	}
	err = eachSecret(p, collected, within, visit)
	return err
}

// branch sets the secrets of struct value v, at key p.
func (s *secretSetter) branch(ctx context.Context, p keypath.Path, n *schema.Node, v reflect.Value) {
	for _, f := range n.Fields {
		if s.err != nil {
			return
		}
		key := p.Field(f.Key)
		tag, ok := parseSecretTag(f.StructField.Tag.Get("secret"))
		if ok {
			fv, err := f.Value(v)
			if err == nil {
				s.set(ctx, key, tag, fv)
			}
			continue
		}
		switch f.Node.Kind {
		case schema.NodeBranch:
			fv, err := f.Value(v)
			if err != nil {
				continue // behind a nil pointer: a section no source configured
			}
			fv = schema.DerefValue(fv)
			kind := fv.Kind()
			if kind == reflect.Struct {
				s.branch(ctx, key, f.Node, fv)
			}
		case schema.NodeMap, schema.NodeList:
			err := eachSecret(key, f.Node, map[*schema.Node]bool{}, s.refuse)
			if err != nil {
				s.err = err
			}
		}
	}
	if n.Remain == nil || s.err != nil {
		return
	}
	err := eachCollectedSecret(p, n.Remain, map[*schema.Node]bool{}, s.refuse)
	if err != nil {
		s.err = err
	}
}

// refuse fails on a secret tag inside a map or list, naming the first.
func (s *secretSetter) refuse(key keypath.Path, tag secretTag) {
	if s.err == nil {
		s.err = fmt.Errorf("config: %s has secret:%q inside a map or list, where one ref cannot name every entry", key, tag.ref)
	}
}

func (s *secretSetter) set(ctx context.Context, key keypath.Path, tag secretTag, field reflect.Value) {
	fail := func(err error) { s.err = fmt.Errorf("resolving secret %q for %s: %w", tag.ref, key, err) }
	got, ok := s.fetched[tag.ref]
	if !ok {
		value, err := s.fetch(ctx, tag.ref)
		switch {
		case errors.Is(err, ErrSecretNotFound):
			got.notFound = true
		case err != nil:
			fail(err)
			return
		default:
			got.value = value
		}
		s.fetched[tag.ref] = got
	}
	if got.notFound {
		if !tag.optional {
			fail(ErrSecretNotFound)
		}
		return
	}
	value := got.value
	if tag.field != "" {
		if got.members == nil {
			err := json.Unmarshal([]byte(got.value), &got.members)
			if err != nil || got.members == nil {
				fail(errors.New("the secret is not a JSON object, so #" + tag.field + " names nothing in it"))
				return
			}
			s.fetched[tag.ref] = got
		}
		member, ok := got.members[tag.field]
		switch {
		case !ok && tag.optional:
			return
		case !ok:
			fail(fmt.Errorf("the secret has no member %q", tag.field))
			return
		}
		value = memberText(member)
	}
	dec, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		DecodeHook:       schema.BuiltinDecodeHook(),
		WeaklyTypedInput: true,
		Result:           field.Addr().Interface(),
	})
	if err == nil {
		err = dec.Decode(value)
	}
	if err != nil {
		// The decoder's message may quote the secret: name the type only.
		fail(errors.New("the secret does not decode into " + gowalker.TypeText(field.Type())))
	}
}

// memberText is a JSON member as the text a field decodes from: a string as
// itself, anything else as its JSON.
func memberText(v any) string {
	s, ok := v.(string)
	if ok {
		return s
	}
	b, _ := json.Marshal(v)
	text := string(b)
	return text
}

// RedactText removes recognizable credentials from text: URL userinfo, PEM
// blocks, credential key/value pairs, Basic/Bearer credentials and JWTs.
// URLs keep their username, host and path when a password is present,
// postgres://alice:[REDACTED]@db.internal/app; userinfo without one is
// withheld whole, https://[REDACTED]@api.internal/. A URL without a scheme,
// //alice:[REDACTED]@db.internal/app, is treated alike.
//
// A URL's query keeps its parameters and loses the value of each one whose
// name has a credential word among its words, the words that make a field
// name a credential's and sig, session, sessionid, sid and cookie:
// https://account.blob.internal/backups?sp=rw&sig=[REDACTED]. So does one
// whose whole name is code, in any letter case, as an OAuth callback's is. A
// name is judged unescaped, an empty value stays empty, and nothing else in
// the URL is re-encoded or reordered. In running text a URL ends at the next space
// or quote, so punctuation straight after one is masked with its last value.
//
// A URL in another's path, query or fragment, or joined to it by a comma, is
// redacted as one on its own is; one without a scheme is recognised there by
// its username and password. A query parameter whose value is an escaped URL
// with a credential loses the value whole.
//
// Other text is retained. This is a diagnostic filter, not a secret
// detector: keep sensitive tags on fields whose values need protection
// regardless of shape.
func RedactText(text string) string {
	masked := redact.Text(text)
	return masked
}
