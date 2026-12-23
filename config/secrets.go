package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/go-viper/mapstructure/v2"

	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

// ErrSecretNotFound is what a [SecretsFrom] fetch function wraps when the
// store has no secret under the ref, so an optional secret can be left unset.
var ErrSecretNotFound = errors.New("secret not found")

// SecretsFrom returns a [SecretPopulator] that sets every field tagged
// secret:"<ref>" to what fetch returns for ref, decoded into the field's type
// as a source value is decoded — a string, an int, a duration:
//
//	type DBConfig struct {
//	    Host     string `koanf:"host" default:"localhost"`
//	    Password string `koanf:"password" secret:"prod/db#password"`
//	    User     string `koanf:"user" secret:"prod/db#username"`
//	    APIKey   string `koanf:"api_key" secret:"prod/api-key,optional"`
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
			at, ref, secretBeneathOK := secretBeneath(key.Any(), f.Node.Elem, map[*schema.Node]bool{})
			if secretBeneathOK {
				s.err = fmt.Errorf("config: %s has secret:%q inside a map or list, where one ref cannot name every entry", at, ref)
			}
		}
	}
}

// secretBeneath finds a secret tag anywhere beneath n, at key p.
func secretBeneath(p keypath.Path, n *schema.Node, seen map[*schema.Node]bool) (keypath.Path, string, bool) {
	if seen[n] {
		return nil, "", false
	}
	seen[n] = true
	switch n.Kind {
	case schema.NodeBranch:
		for _, f := range n.Fields {
			tag, ok := parseSecretTag(f.StructField.Tag.Get("secret"))
			if ok {
				field := p.Field(f.Key)
				return field, tag.ref, true
			}
			at, ref, ok := secretBeneath(p.Field(f.Key), f.Node, seen)
			if ok {
				return at, ref, true
			}
		}
	case schema.NodeMap, schema.NodeList:
		path, s, ok := secretBeneath(p.Any(), n.Elem, seen)
		return path, s, ok
	}
	return nil, "", false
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
