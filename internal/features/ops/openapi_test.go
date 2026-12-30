package ops

import (
	"fmt"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// checkSpec reports what a client of the document could not read: invalid
// YAML, a key that is there twice, and references to nothing.
func checkSpec(spec string) error {
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(spec), &document); err != nil {
		return err
	}
	// Only decoding into values compares the keys of a mapping.
	var values any
	if err := document.Decode(&values); err != nil {
		return err
	}
	var dangling []string
	checkReferences(&document, &document, &dangling)
	if len(dangling) > 0 {
		return fmt.Errorf("references without a target:\n%s", strings.Join(dangling, "\n"))
	}
	return nil
}

func checkReferences(document, node *yaml.Node, dangling *[]string) {
	if node.Kind == yaml.MappingNode {
		if target := member(node, "$ref"); target != nil && !hasTarget(document, target.Value) {
			*dangling = append(*dangling, fmt.Sprintf("line %d: %s", target.Line, target.Value))
		}
	}
	for _, child := range node.Content {
		checkReferences(document, child, dangling)
	}
}

// hasTarget reports whether a reference, like #/components/schemas/Plan, leads
// to something in the document.
func hasTarget(document *yaml.Node, reference string) bool {
	path, ok := strings.CutPrefix(reference, "#/")
	if !ok || len(document.Content) == 0 {
		return false
	}
	node := document.Content[0]
	for part := range strings.SplitSeq(path, "/") {
		if node = member(node, strings.NewReplacer("~1", "/", "~0", "~").Replace(part)); node == nil {
			return false
		}
	}
	return true
}

// member is the value of key in a mapping, or nil.
func member(node *yaml.Node, key string) *yaml.Node {
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func TestOpenAPISpecIsSound(t *testing.T) {
	if err := checkSpec(openAPISpec); err != nil {
		t.Error(err)
	}
}

func TestSpecFaultsAreFound(t *testing.T) {
	for name, tc := range map[string]struct{ spec, want string }{
		"sound":                  {"a: { $ref: '#/b/c' }\nb: { c: 1 }", ""},
		"invalid":                {"a: The plan: with a colon", "mapping values are not allowed"},
		"a key twice":            {"a: { b: 1, b: 2 }", "already defined"},
		"a missing target":       {"a: { $ref: '#/b/d' }\nb: { c: 1 }", "line 1: #/b/d"},
		"a target below a value": {"a:\n  - $ref: '#/b/c/d'\nb: { c: 1 }", "line 2: #/b/c/d"},
	} {
		err := checkSpec(tc.spec)
		if (err == nil) != (tc.want == "") || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}
