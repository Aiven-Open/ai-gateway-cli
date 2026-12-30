// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package harness

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/lexer"
	"github.com/goccy/go-yaml/parser"
	"github.com/goccy/go-yaml/token"

	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
)

// ReadYAML is ReadJSON for the YAML mapping at path; a missing or empty file is an empty mapping.
func ReadYAML(path string) ([]byte, map[string]any, error) {
	data, err := fsutil.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, map[string]any{}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	// Each harness reads one document, and the first of several would not be the configuration it uses. The size
	// is checked first, so that nothing parses a file over the limit.
	refused := len(data) > maxYAML
	if !refused {
		file, err := parser.ParseBytes(data, parser.ParseComments)
		if err == nil {
			_, ok := singleDocument(data, file)
			refused = !ok
		}
	}
	if refused {
		return nil, nil, fmt.Errorf(
			"%s must contain one YAML mapping of at most 1 MiB; fix or move it, then retry",
			path,
		)
	}
	cfg, err := decodeYAML(path, data)
	return data, cfg, err
}

// maxYAML bounds the copies a merge and its preview make of a harness's own file.
const maxYAML = 1 << 20

func decodeYAML(path string, data []byte) (map[string]any, error) {
	var decoded any
	if err := yaml.Unmarshal(data, &decoded); err != nil {
		return nil, fmt.Errorf("%s is not a YAML object; fix or move it, then retry", path)
	}
	if decoded == nil {
		return map[string]any{}, nil
	}
	cfg, ok := decoded.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s is not a YAML object; fix or move it, then retry", path)
	}
	return cfg, nil
}

// MergeYAML sets parent.key to value in src, the content of path (nil when it is missing), while retaining unrelated
// AST nodes and their comments.
func MergeYAML(path string, src []byte, parent, key string, value any) ([]byte, error) {
	before, err := decodeYAML(path, src)
	if err != nil {
		return nil, err
	}
	// Decouple YAML alias references before comparing the owned edit to unrelated values.
	copyData, err := yaml.Marshal(before)
	if err != nil {
		return nil, fmt.Errorf("copy %s: %w", path, err)
	}
	if err := yaml.Unmarshal(copyData, &before); err != nil {
		return nil, fmt.Errorf("copy %s: %w", path, err)
	}
	raw := src
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}\n")
	} else if commentsOnly(raw) {
		raw = append(raw, []byte("\n{}\n")...)
	}
	file, err := parser.ParseBytes(raw, parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("%s must contain one YAML mapping; fix or move it, then retry", path)
	}
	doc, ok := singleDocument(raw, file)
	if !ok || doc == nil {
		return nil, fmt.Errorf("%s must contain one YAML mapping; fix or move it, then retry", path)
	}
	root, ok := mappingNode(doc.Body)
	var comment *ast.CommentGroupNode
	empty := false
	switch node := doc.Body.(type) {
	case nil:
		empty = true
	case *ast.NullNode:
		comment, empty = node.GetComment(), true
	case *ast.CommentGroupNode:
		comment, empty = node, true
	}
	if empty {
		emptyFile, err := parser.ParseBytes([]byte("{}\n"), 0)
		if err != nil {
			return nil, fmt.Errorf("initialize %s: %w", path, err)
		}
		root = emptyFile.Docs[0].Body.(*ast.MappingNode)
		if err := root.SetComment(comment); err != nil {
			return nil, fmt.Errorf("preserve %s comment: %w", path, err)
		}
		doc.Body, ok = root, true
	}
	if !ok {
		return nil, fmt.Errorf("%s must contain a YAML mapping; fix or move it, then retry", path)
	}
	for i, entry := range root.Values {
		if keyName(entry.Key) != parent {
			continue
		}
		mapping, ok := mappingNode(entry.Value)
		if !ok && blank(before[parent]) {
			// A parent with no value is dropped with its comment, and added below as a mapping the way an absent one is.
			root.Values = slices.Delete(root.Values, i, i+1)
			break
		}
		if !ok {
			return nil, fmt.Errorf(
				"%s: %s must be a direct YAML mapping; fix or move it, then retry",
				path,
				parent,
			)
		}
		patch, err := yaml.Marshal(map[string]any{key: value})
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", path, err)
		}
		var comment *ast.CommentGroupNode
		for _, child := range mapping.Values {
			if keyName(child.Key) == key {
				comment = child.Value.GetComment()
			}
		}
		patchFile, err := parser.ParseBytes(patch, 0)
		if err != nil {
			return nil, fmt.Errorf("merge %s: %w", path, err)
		}
		patchMapping := patchFile.Docs[0].Body.(*ast.MappingNode)
		replaced := false
		for _, child := range mapping.Values {
			if keyName(child.Key) == key {
				if err := child.Replace(patchMapping.Values[0].Value); err != nil {
					return nil, fmt.Errorf("replace %s: %w", path, err)
				}
				replaced = true
				break
			}
		}
		if !replaced {
			mapping.Merge(patchMapping)
		}
		for _, child := range mapping.Values {
			if keyName(child.Key) == key && comment != nil {
				if err := child.Value.SetComment(comment); err != nil {
					return nil, fmt.Errorf("preserve %s comment: %w", path, err)
				}
			}
		}
		mapping.IsFlowStyle = false
		return checkedYAML(path, file, before, parent, key, value)
	}
	patch, err := yaml.Marshal(map[string]any{parent: map[string]any{key: value}})
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", path, err)
	}
	patchFile, err := parser.ParseBytes(patch, 0)
	if err != nil {
		return nil, fmt.Errorf("merge %s: %w", path, err)
	}
	root.Merge(patchFile.Docs[0].Body.(*ast.MappingNode))
	root.IsFlowStyle = false
	return checkedYAML(path, file, before, parent, key, value)
}

// singleDocument returns the single YAML document in file (nil when the file holds only comments or directives), or
// ok=false when the stream contains more than one document. Token inspection catches streams that goccy/go-yaml's
// parser truncates (such as leading "---\n---") as well as trailing "---" or content after "...", so ReadYAML and
// MergeYAML select the same document and reject streams single-document loaders refuse.
func singleDocument(data []byte, file *ast.File) (*ast.DocumentNode, bool) {
	headers, directiveLine, seenValue, seenEnd := 0, 0, false, false
	for _, tk := range lexer.Tokenize(string(data)) {
		if tk.Type == token.CommentType {
			continue
		}
		if seenEnd {
			return nil, false
		}
		if directiveLine != 0 && tk.Position != nil && tk.Position.Line == directiveLine {
			continue
		}
		directiveLine = 0
		switch tk.Type {
		case token.DirectiveType:
			if headers > 0 || seenValue {
				return nil, false
			}
			if tk.Position != nil {
				directiveLine = tk.Position.Line
			}
		case token.DocumentHeaderType:
			headers++
			if headers > 1 || seenValue {
				return nil, false
			}
		case token.DocumentEndType:
			if headers == 0 && !seenValue {
				return nil, false
			}
			seenEnd = true
		default:
			seenValue = true
		}
	}
	var selected *ast.DocumentNode
	for _, doc := range file.Docs {
		if doc.Start == nil {
			switch doc.Body.(type) {
			case nil, *ast.CommentGroupNode, *ast.DirectiveNode:
				continue
			}
		}
		if selected != nil {
			return nil, false
		}
		selected = doc
	}
	return selected, true
}

// blank is a parent written with no value, as in "model:" or "model: ”", which a mapping replaces without loss.
func blank(value any) bool { return value == nil || value == "" }

func commentsOnly(data []byte) bool {
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) > 0 && line[0] != '#' {
			return false
		}
	}
	return true
}

func mappingNode(node ast.Node) (*ast.MappingNode, bool) {
	switch n := node.(type) {
	case *ast.MappingNode:
		return n, true
	case *ast.AnchorNode:
		return mappingNode(n.Value)
	case *ast.TagNode:
		return mappingNode(n.Value)
	}
	return nil, false
}

func keyName(node ast.MapKeyNode) string {
	if n, ok := node.(*ast.StringNode); ok {
		return n.Value
	}
	return node.String()
}

func checkedYAML(
	path string,
	file *ast.File,
	before map[string]any,
	parent, key string,
	value any,
) ([]byte, error) {
	data := []byte(file.String())
	// ReadYAML refuses a file over the limit, so setup must not write one.
	if len(data) > maxYAML {
		return nil, fmt.Errorf("%s would grow past 1 MiB; shorten it, then retry", path)
	}
	var after map[string]any
	if err := yaml.Unmarshal(data, &after); err != nil {
		return nil, fmt.Errorf("generated %s cannot preserve YAML: %w", path, err)
	}
	owned, ok := before[parent].(map[string]any)
	if !blank(before[parent]) && !ok {
		return nil, fmt.Errorf("%s: %s is not a YAML mapping", path, parent)
	}
	if owned == nil {
		owned = map[string]any{}
		before[parent] = owned
	}
	owned[key] = value
	expected, err := yaml.Marshal(before)
	if err != nil {
		return nil, fmt.Errorf("encode expected %s: %w", path, err)
	}
	var normalized map[string]any
	if err := yaml.Unmarshal(expected, &normalized); err != nil {
		return nil, fmt.Errorf("decode expected %s: %w", path, err)
	}
	if !reflect.DeepEqual(after, normalized) {
		return nil, fmt.Errorf(
			"%s: the edit would change unrelated YAML aliases; "+
				"make the owned mapping independent, then retry",
			path,
		)
	}
	return data, nil
}
