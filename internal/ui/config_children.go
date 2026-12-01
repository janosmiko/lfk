package ui

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
)

// ChildRule finds children of a parent kind through a label selector.
type ChildRule struct {
	Kind          string `json:"kind" yaml:"kind"`
	Selector      string `json:"selector" yaml:"selector"`
	AllNamespaces bool   `json:"all_namespaces" yaml:"all_namespaces"`
}

// ConfigChildren maps a lowercase parent kind to its validated child rules.
var ConfigChildren map[string][]ChildRule

// ChildRulesFor returns the child rules of a parent kind, matched case-insensitively.
func ChildRulesFor(kind string) []ChildRule {
	return ConfigChildren[strings.ToLower(kind)]
}

// HasChildRules reports whether a parent kind has at least one child rule.
func HasChildRules(kind string) bool {
	return len(ChildRulesFor(kind)) > 0
}

// RenderChildSelector fills the selector template from vars (name, namespace,
// uid) and checks that the result parses as a label selector.
func RenderChildSelector(selector string, vars map[string]string) (string, error) {
	if strings.TrimSpace(selector) == "" {
		return "", errors.New("empty selector")
	}
	var pairs []string
	for _, k := range []string{"name", "namespace", "uid"} {
		ph := "{{." + k + "}}"
		if !strings.Contains(selector, ph) {
			continue
		}
		if vars[k] == "" {
			return "", fmt.Errorf("%s is empty, selector uses %s", k, ph)
		}
		if errs := validation.IsValidLabelValue(vars[k]); len(errs) > 0 {
			return "", fmt.Errorf("%s %q is not a valid label value: %s", k, vars[k], errs[0])
		}
		pairs = append(pairs, ph, vars[k])
	}
	out := strings.NewReplacer(pairs...).Replace(selector)
	if strings.Contains(out, "{{") || strings.Contains(out, "}}") {
		return "", fmt.Errorf("unknown placeholder in selector %q", selector)
	}
	sel, err := labels.Parse(out)
	if err != nil {
		return "", fmt.Errorf("invalid label selector %q: %w", out, err)
	}
	if sel.Empty() {
		return "", errors.New("selector selects everything")
	}
	return out, nil
}

// Short values check selector syntax only. RenderChildSelector re-checks the
// real values, so a rule near the 63-character label limit still loads.
var dummyChildVars = map[string]string{"name": "n", "namespace": "n", "uid": "n"}

// childWarnOut is stderr because LoadConfig runs before logger.Init.
var childWarnOut io.Writer = os.Stderr

func warnChild(format string, args ...any) {
	_, _ = fmt.Fprintf(childWarnOut, "lfk: "+format+"\n", args...)
}

func applyChildren(cfg configFile) {
	ConfigChildren = nil
	for _, parent := range slices.Sorted(maps.Keys(cfg.Children)) {
		rules := cfg.Children[parent]
		key := strings.ToLower(parent)
		if key == "pod" {
			if len(rules) > 0 {
				warnChild("ignoring children config for Pod, pods drill into containers")
			}
			continue
		}
		for _, r := range rules {
			if strings.TrimSpace(r.Kind) == "" {
				warnChild("ignoring children rule without kind under %s", parent)
				continue
			}
			if _, err := RenderChildSelector(r.Selector, dummyChildVars); err != nil {
				warnChild("ignoring invalid children rule %s/%s: %v", parent, r.Kind, err)
				continue
			}
			if ConfigChildren == nil {
				ConfigChildren = make(map[string][]ChildRule, len(cfg.Children))
			}
			ConfigChildren[key] = append(ConfigChildren[key], r)
		}
	}
}
