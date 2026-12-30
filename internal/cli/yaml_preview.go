// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
	"github.com/goccy/go-yaml/token"

	"github.com/aiven-open/ai-gateway-cli/internal/redact"
)

var yamlCredential = regexp.MustCompile(`(?i)^` + redact.Name + `$`)

// credentialName reports whether a YAML field name may hold a credential.
func credentialName(name string) bool {
	return yamlCredential.MatchString(name)
}

// YAML admits unquoted and block values; quoted-string redaction cannot protect its original diff side. A preview of
// two sides records both with yamlRecord before rendering either, so a value one side hides is hidden on the other.
func (r redactor) yaml(text string) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	file, err := parser.ParseBytes([]byte(text), parser.ParseComments)
	if err != nil || r.yamlRecord(text) != nil {
		return "<redacted: YAML preview unavailable>\n"
	}
	placed := map[*ast.StringNode]bool{}
	for _, doc := range file.Docs {
		if doc.Body != nil {
			ast.Walk(yamlRedactor{r, placed}, doc)
		}
	}
	return file.String()
}

// yamlRecord records every credential value of text, so that rendering any side hides it. Recording again changes
// nothing.
func (r redactor) yamlRecord(text string) error {
	// Expand aliases before rendering: the same credential may also occur at its noncredential anchor. Unmarshal
	// would decode only the first document.
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var expanded any
		if err := dec.Decode(&expanded); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		r.yamlValues(expanded, "", false, "")
	}
}

// yamlValues records the credential values under field, its container when nested; key is the value's own name when
// it is a direct member of that container, which keeps the project selector inside a headers map.
func (r redactor) yamlValues(value any, field string, nested bool, key string) {
	switch value := value.(type) {
	case map[string]any:
		for k, child := range value {
			name, inside, member := k, false, ""
			// Hermes reads a key from model.api; under providers the same name is an endpoint and stays visible.
			if field == "model" && k == "api" {
				name = "api_key"
			}
			if credentialName(field) {
				name, inside = field, true
				if !nested {
					member = k
				}
			}
			r.yamlValues(child, name, inside, member)
		}
	case []any:
		for _, child := range value {
			r.yamlValues(child, field, true, "")
		}
	case nil:
	default:
		text := fmt.Sprint(value)
		// Inside a list or object the name is the container's, so no value there is kept as a token count.
		kept := r.keeps(field+":", strconv.Quote(text))
		if nested {
			kept = r.located(strings.ToLower(field), text) ||
				key != "" && r.selector(strings.ToLower(field), strings.ToLower(key), text)
		}
		if credentialName(field) && !kept {
			r.mask(text)
		}
	}
}

// yamlRedactor hides YAML values in place. placed holds the placeholders it put in, which the walk then reaches again;
// they are told apart from a value by identity, since a decoded value can hold any text, the marker included.
type yamlRedactor struct {
	redactor
	placed map[*ast.StringNode]bool
}

func (r yamlRedactor) Visit(node ast.Node) ast.Visitor {
	switch node := node.(type) {
	case *ast.MappingValueNode:
		node.Value = r.value(node.Key.GetToken().Value, node.Value)
	case *ast.SequenceNode:
		for i, value := range node.Values {
			node.Values[i] = r.value("", value)
		}
	}
	return r
}

func (r yamlRedactor) value(name string, node ast.Node) ast.Node {
	if value, ok := node.(*ast.StringNode); ok &&
		(r.placed[value] || r.listKeeps(name+":", strconv.Quote(value.Value))) {
		return node
	}
	if entries := mappingEntries(node); entries != nil && credentialName(name) {
		// A mapping under a credential name, such as headers, keeps its names and the project selector; every
		// other value in it is hidden, as lists does for a JSON or TOML object.
		for _, e := range entries {
			if s, ok := e.Value.(*ast.StringNode); ok &&
				r.selector(strings.ToLower(name), strings.ToLower(e.Key.GetToken().Value), s.Value) {
				continue
			}
			e.Value = r.maskNode(e.Value)
		}
		return node
	}
	if _, empty := node.(*ast.NullNode); empty {
		return node
	}
	var value any
	if err := yaml.NodeToValue(node, &value); err != nil {
		value = node.String()
	}
	text := fmt.Sprint(value)
	if (!credentialName(name) || redact.Count(strings.ToLower(name), text)) && r.seen[text] == 0 {
		return node
	}
	return r.maskNode(node)
}

// maskNode replaces node with the placeholder for its value.
func (r yamlRedactor) maskNode(node ast.Node) ast.Node {
	var value any
	if err := yaml.NodeToValue(node, &value); err != nil {
		value = node.String()
	}
	// Without the marker: the printer would escape it as text the later passes cannot recognise, leaving \x00 in the
	// preview. placed marks the node as a placeholder instead.
	masked := strings.TrimPrefix(r.mask(fmt.Sprint(value)), r.marker)
	position := *node.GetToken().Position
	replacement := ast.String(token.New(masked, masked, &position))
	replacement.GetToken().Type = token.DoubleQuoteType
	r.placed[replacement] = true
	return replacement
}

// mappingEntries are the entries of a block or flow mapping, or nil when node is not one.
func mappingEntries(node ast.Node) []*ast.MappingValueNode {
	switch node := node.(type) {
	case *ast.MappingNode:
		return node.Values
	case *ast.MappingValueNode:
		return []*ast.MappingValueNode{node}
	}
	return nil
}
