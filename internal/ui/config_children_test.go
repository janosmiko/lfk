package ui

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func withChildrenConfig(t *testing.T, cfg configFile) {
	t.Helper()
	orig := ConfigChildren
	t.Cleanup(func() { ConfigChildren = orig })
	ConfigChildren = nil
	applyChildren(cfg)
}

func TestRenderChildSelector(t *testing.T) {
	vars := map[string]string{"name": "t1", "namespace": "ns1", "uid": "abc-123"}
	tests := []struct {
		name, selector, want string
		wantErr              bool
	}{
		{"uid", "example.com/task-uid={{.uid}}", "example.com/task-uid=abc-123", false},
		{"all vars", "a={{.name}},b={{.namespace}}", "a=t1,b=ns1", false},
		{"empty", "", "", true},
		{"blank", "   ", "", true},
		{"unknown var", "a={{.nope}}", "", true},
		{"bad template", "a={{.uid", "", true},
		{"bad selector", "a in ({{.uid}}", "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RenderChildSelector(tc.selector, vars)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestRenderChildSelector_RejectsUnsafeInput(t *testing.T) {
	vars := map[string]string{"name": "t1", "namespace": "ns1", "uid": "abc"}
	for name, sel := range map[string]string{
		"template function": `a={{printf "x"}}`,
		"template range":    "a={{range .}}x{{end}}",
		"unknown field":     "a={{.Name}}",
		"stray braces":      "a=}}x",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := RenderChildSelector(sel, vars)
			require.Error(t, err)
		})
	}

	t.Run("value that adds selector terms", func(t *testing.T) {
		_, err := RenderChildSelector("a={{.name}}", map[string]string{"name": "x,env!=y", "namespace": "n", "uid": "u"})
		require.Error(t, err)
	})

	t.Run("render that selects everything", func(t *testing.T) {
		_, err := RenderChildSelector("{{.name}}", map[string]string{"name": "", "namespace": "n", "uid": "u"})
		require.Error(t, err)
	})
}

func TestRenderChildSelector_ValidatesOnlyUsedPlaceholders(t *testing.T) {
	vars := map[string]string{"name": strings.Repeat("n", 70), "namespace": "ns", "uid": "abc"}

	got, err := RenderChildSelector("example.com/task-uid={{.uid}}", vars)
	require.NoError(t, err)
	assert.Equal(t, "example.com/task-uid=abc", got)

	_, err = RenderChildSelector("a={{.name}}", vars)
	require.Error(t, err)
}

func TestRenderChildSelector_RejectsEmptyUsedValue(t *testing.T) {
	vars := map[string]string{"name": "n", "namespace": "", "uid": "abc"}

	_, err := RenderChildSelector("a={{.namespace}}", vars)
	require.Error(t, err)

	got, err := RenderChildSelector("a={{.uid}}", vars)
	require.NoError(t, err)
	assert.Equal(t, "a=abc", got)
}

func TestRenderChildSelector_TooLongValueFails(t *testing.T) {
	_, err := RenderChildSelector("k={{.uid}}", map[string]string{"uid": strings.Repeat("a", 70)})
	require.Error(t, err)
}

func TestApplyChildren_LowercasesKindAndKeepsRules(t *testing.T) {
	withChildrenConfig(t, configFile{Children: map[string][]ChildRule{
		"Task": {
			{Kind: "Pod", Selector: "x={{.uid}}", AllNamespaces: true},
			{Kind: "Job", Selector: "x={{.uid}}"},
		},
	}})
	rules := ChildRulesFor("Task")
	require.Len(t, rules, 2)
	assert.Equal(t, "Pod", rules[0].Kind)
	assert.True(t, rules[0].AllNamespaces)
	assert.False(t, rules[1].AllNamespaces)
	assert.Len(t, ChildRulesFor("task"), 2, "lookup is case-insensitive")
	assert.Empty(t, ChildRulesFor("Other"))
}

func TestApplyChildren_DropsInvalidRules(t *testing.T) {
	withChildrenConfig(t, configFile{Children: map[string][]ChildRule{
		"Task": {
			{Kind: "", Selector: "x={{.uid}}"},
			{Kind: "Pod", Selector: ""},
			{Kind: "Pod", Selector: "x={{.bogus}}"},
			{Kind: "Pod", Selector: "x in ({{.uid}}"},
			{Kind: "Job", Selector: "ok={{.uid}}"},
		},
		"Pod":   {{Kind: "Job", Selector: "x={{.uid}}"}},
		"Empty": nil,
	}})
	rules := ChildRulesFor("Task")
	require.Len(t, rules, 1)
	assert.Equal(t, "Job", rules[0].Kind)
	assert.Empty(t, ChildRulesFor("Pod"), "Pod parents drill into containers")
	assert.False(t, HasChildRules("Pod"))
	assert.True(t, HasChildRules("Task"))
	assert.False(t, HasChildRules("Empty"))
}

func TestApplyChildren_MergesCaseEquivalentKeys(t *testing.T) {
	withChildrenConfig(t, configFile{Children: map[string][]ChildRule{
		"Task": {{Kind: "Pod", Selector: "x={{.uid}}"}},
		"task": {{Kind: "Job", Selector: "x={{.uid}}"}},
	}})
	rules := ChildRulesFor("Task")
	require.Len(t, rules, 2)
	assert.Equal(t, "Pod", rules[0].Kind, "sorted key order is deterministic")
	assert.Equal(t, "Job", rules[1].Kind)
}

func TestApplyChildren_AcceptsSelectorNearLabelLimit(t *testing.T) {
	sel := "k=" + strings.Repeat("a", 60) + "{{.name}}"
	withChildrenConfig(t, configFile{Children: map[string][]ChildRule{"Task": {{Kind: "Pod", Selector: sel}}}})
	assert.True(t, HasChildRules("Task"), "the real name decides the length, not a dummy")
}

func TestApplyChildren_WarnsOnStderrWriter(t *testing.T) {
	var buf bytes.Buffer
	orig := childWarnOut
	childWarnOut = &buf
	t.Cleanup(func() { childWarnOut = orig })

	withChildrenConfig(t, configFile{Children: map[string][]ChildRule{"Task": {{Kind: "Pod", Selector: "x in ({{.uid}}"}}}})

	assert.Contains(t, buf.String(), "children")
	assert.Contains(t, buf.String(), "Pod")
}

func TestApplyChildren_NoConfigClearsGlobal(t *testing.T) {
	withChildrenConfig(t, configFile{Children: map[string][]ChildRule{"Task": {{Kind: "Job", Selector: "x={{.uid}}"}}}})
	applyChildren(configFile{})
	assert.False(t, HasChildRules("Task"))
}
