package app

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMergeColumnToggleEntries_KindLeadsDefaultOrder(t *testing.T) {
	builtins := []columnToggleEntry{
		{key: "Name", visible: true, builtin: true},
		{key: "Namespace", visible: true, builtin: true},
		{key: "Age", visible: true, builtin: true},
	}
	extras := []columnToggleEntry{{key: "Changed", visible: true}, {key: "KIND", visible: true}}

	merged := mergeColumnToggleEntries(builtins, extras, nil)
	keys := make([]string, len(merged))
	for i, e := range merged {
		keys[i] = e.key
	}
	assert.Equal(t, []string{"Name", "KIND", "Namespace", "Age", "Changed"}, keys)

	merged = mergeColumnToggleEntries(builtins, extras, []string{"Name", "Namespace", "KIND"})
	assert.Equal(t, "KIND", merged[2].key, "saved order wins")
}
