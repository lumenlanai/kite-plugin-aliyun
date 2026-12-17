package aliyun

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
)

var hidden = text("zh", "mcp.result.hidden", nil)

func credentialForms(values [][]byte) []string {
	seen := make(map[string]struct{})
	add := func(form string) {
		if form != "" {
			seen[form] = struct{}{}
			seen[strings.ReplaceAll(form, "/", `\/`)] = struct{}{}
		}
	}
	for _, value := range values {
		add(string(value))
		for _, variant := range secretVariants(value) {
			add(string(variant.Data))
			clear(variant.Data)
		}
	}
	forms := make([]string, 0, len(seen))
	for form := range seen {
		forms = append(forms, form)
	}
	slices.SortFunc(forms, func(a, b string) int {
		if order := cmp.Compare(len(b), len(a)); order != 0 {
			return order
		}
		return cmp.Compare(a, b)
	})
	return forms
}

// redact preserves the structure and numbers of decoded JSON values.
func redact(value any, credentials ...[]byte) any {
	forms := credentialForms(credentials)
	if len(forms) == 0 {
		return value
	}
	pairs := make([]string, 0, 2*len(forms))
	for _, form := range forms {
		pairs = append(pairs, form, hidden)
	}
	replace := strings.NewReplacer(pairs...)
	var walk func(any) any
	walk = func(value any) any {
		switch v := value.(type) {
		case string:
			return replace.Replace(v)
		case []any:
			for i, item := range v {
				v[i] = walk(item)
			}
			return v
		case map[string]any:
			out := make(map[string]any, len(v))
			for key, item := range v {
				out[replace.Replace(key)] = walk(item)
			}
			return out
		case json.Number:
			if clean := replace.Replace(string(v)); clean != string(v) {
				return clean
			}
		}
		return value
	}
	return walk(value)
}
