package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReloadTags_CollectionInheritanceAndSharedType(t *testing.T) {
	type plain struct {
		Rate int `config:"rate"`
	}
	type cfg struct {
		Live map[string]plain `config:"live" reload:"live"`
		Boot []plain          `config:"boot"`
	}
	for key, class := range map[string]string{`live["x"].rate`: ReloadLive, "live[*].rate": ReloadLive, "boot[2].rate": ReloadRestart} {
		f, err := FieldFor[cfg](key)
		require.NoError(t, err)
		assert.Equal(t, class, f.Reload)
	}
	type shared struct {
		Rate int `config:"rate" reload:"live"`
	}
	type invalid struct {
		Left  shared `config:"left"`
		Right shared `config:"right"`
	}
	_, err := FieldsChecked[invalid]()
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "left")
	assert.Contains(t, err.Error(), "right")
}

func TestReloadTags_InlineInheritanceAndValidation(t *testing.T) {
	type inner struct {
		Live    int `config:"live" reload:"live"`
		Inherit int `config:"inherit"`
	}
	type cfg struct {
		Inline inner `config:",squash" reload:"restart"`
	}
	f, err := FieldFor[cfg]("live")
	require.NoError(t, err)
	assert.Equal(t, ReloadLive, f.Reload)
	f, err = FieldFor[cfg]("inherit")
	require.NoError(t, err)
	assert.Equal(t, ReloadRestart, f.Reload)
	type wrapper struct {
		Inline inner `config:",squash"`
	}
	type reused struct {
		Left  wrapper `config:"left"`
		Right wrapper `config:"right"`
	}
	_, err = FieldsChecked[reused]()
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "left")
	assert.Contains(t, err.Error(), "right")
	_, err = FieldsChecked[struct {
		Value int `config:"value" reload:""`
	}]()
	require.ErrorIs(t, err, ErrSchema)
}

type reloadEmptySection struct{}

type ReloadClassed struct {
	Port int `config:"port" reload:"live"`
}

// The reload check reads every declaration on every route: an empty squashed
// section's own tag, a squashed pointer's, and a section type reached through
// pointers, map entries and list elements, whose tags two keys would share.
func TestReloadTags_DeclarationsOnEveryRoute(t *testing.T) {
	_, err := FieldsChecked[struct {
		reloadEmptySection `config:",squash" reload:""`
		Port               int `config:"port"`
	}]()
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), `field reloadEmptySection has invalid reload class ""`)

	_, err = FieldsChecked[struct {
		*ReloadClassed `config:",squash" reload:"two words"`
	}]()
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), `field ReloadClassed has invalid reload class "two words"`)

	for name, check := range map[string]func() error{
		"pointers": func() error {
			_, fieldsErr := FieldsChecked[struct {
				A *ReloadClassed `config:"a"`
				B *ReloadClassed `config:"b"`
			}]()
			return fieldsErr
		},
		"map entries and list elements": func() error {
			_, fieldsErr := FieldsChecked[struct {
				A map[string]ReloadClassed `config:"a"`
				B []*ReloadClassed         `config:"b"`
			}]()
			return fieldsErr
		},
	} {
		t.Run(name, func(t *testing.T) {
			checkErr := check()
			require.ErrorIs(t, checkErr, ErrSchema)
			assert.Contains(t, checkErr.Error(), "is shared by a")
			assert.Contains(t, checkErr.Error(), " and b")
		})
	}

	// One route to a classed section, however deep, is not shared.
	_, err = FieldsChecked[struct {
		Outer struct {
			reloadEmptySection `config:",squash"`
			Items              map[string][]ReloadClassed `config:"items"`
		} `config:"outer"`
	}]()
	require.NoError(t, err)
}

type reloadRecursive struct {
	Name  string           `config:"name" reload:"live"`
	Child *reloadRecursive `config:"child"`
}

type reloadRecursiveList struct {
	Name     string                 `config:"name" reload:"live"`
	Children []*reloadRecursiveList `config:"children"`
}

// A recursive section that declares reload tags is reached at every depth of
// its recursion, whether the cycle closes on the section or on a pointer to it.
func TestReloadTags_RecursiveSectionsAreShared(t *testing.T) {
	tests := []struct {
		name   string
		check  func() error
		shared string
	}{
		{"the root", func() error { _, err := FieldsChecked[reloadRecursive](); return err }, "$ and child"},
		{"a section", func() error {
			_, err := FieldsChecked[struct {
				N reloadRecursive `config:"n"`
			}]()
			return err
		}, "n and n.child"},
		{"a pointer section", func() error {
			_, err := FieldsChecked[struct {
				N *reloadRecursive `config:"n"`
			}]()
			return err
		}, "n and n.child"},
		{"list elements", func() error {
			_, err := FieldsChecked[struct {
				N []*reloadRecursive `config:"n"`
			}]()
			return err
		}, "n[*] and n[*].child"},
		{"map entries", func() error {
			_, err := FieldsChecked[struct {
				N map[string]*reloadRecursive `config:"n"`
			}]()
			return err
		}, "n[*] and n[*].child"},
		{"through its own list", func() error {
			_, err := FieldsChecked[struct {
				N *reloadRecursiveList `config:"n"`
			}]()
			return err
		}, "n and n.children[*]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.check()
			require.ErrorIs(t, err, ErrSchema)
			assert.Contains(t, err.Error(), "is shared by "+tt.shared+";")
		})
	}
}
