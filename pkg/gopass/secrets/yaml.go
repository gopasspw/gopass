// Package secrets provides the different secret types that gopass supports.
package secrets

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/set"
	"go.yaml.in/yaml/v3"
)

const maxYAMLDepth = 64

// make sure that YAML implements Secret.
var _ gopass.Secret = &YAML{}

// ErrNoYAML is returned when no YAML section is found.
var ErrNoYAML = fmt.Errorf("no YAML marker")

// ErrNotSupported is returned when a method is not supported.
var ErrNotSupported = fmt.Errorf("not supported")

// YAML is a gopass secret that contains a parsed YAML data structure.
// This is a legacy data type that is discouraged for new users as YAML
// is neither trivial nor intuitive for users manually editing secrets (e.g.
// unquoted phone numbers being parsed as octal and such).
//
// Format:
// ------
// Line | Description
//
//	  0 | Password
//	1-n | Body
//	n+1 | Separator ("---")
//	n+2 | YAML content.
type YAML struct {
	password string
	data     map[string]any
	doc      *yaml.Node
	body     string
}

// Keys returns all keys from the YAML data.
func (y *YAML) Keys() []string {
	return set.SortedKeys(y.data)
}

// Get returns the first value of a single key.
// It supports nested path expressions (e.g. "a.b", "a/b", "a[0].b").
func (y *YAML) Get(key string) (string, bool) {
	if y.data == nil {
		y.data = make(map[string]any)
	}

	if v, found := y.data[key]; found {
		return formatYAMLValue(v), found
	}

	if v, found := lookupYAMLPath(y.data, key); found {
		return formatYAMLValue(v), true
	}

	return "", false
}

func formatYAMLValue(v any) string {
	if v == nil {
		return ""
	}

	return fmt.Sprintf("%v", v)
}

type yamlPathSegment struct {
	key     string
	index   int
	isIndex bool
}

func parseYAMLPath(path string) ([]yamlPathSegment, bool) {
	if path == "" {
		return nil, false
	}

	i := 0
	if path[0] == '.' || path[0] == '/' {
		i = 1
	}
	if i >= len(path) {
		return nil, false
	}

	var segs []yamlPathSegment
	for i < len(path) {
		var (
			seg  yamlPathSegment
			next int
			ok   bool
		)
		if path[i] == '[' {
			seg, next, ok = parseYAMLBracketSegment(path, i)
		} else {
			seg, next, ok = parseYAMLKeySegment(path, i)
		}
		if !ok {
			return nil, false
		}
		segs = append(segs, seg)
		i = next

		if i < len(path) && (path[i] == '.' || path[i] == '/') {
			i++
			if i >= len(path) {
				return nil, false
			}
		}
	}

	if len(segs) == 0 {
		return nil, false
	}

	return segs, true
}

func parseYAMLBracketSegment(path string, start int) (yamlPathSegment, int, bool) {
	end := strings.IndexByte(path[start+1:], ']')
	if end <= 0 {
		return yamlPathSegment{}, 0, false
	}

	idxStr := path[start+1 : start+1+end]
	idx, err := strconv.Atoi(idxStr)
	if err != nil || idx < 0 {
		return yamlPathSegment{}, 0, false
	}

	return yamlPathSegment{index: idx, isIndex: true}, start + 1 + end + 1, true
}

func parseYAMLKeySegment(path string, start int) (yamlPathSegment, int, bool) {
	var sb strings.Builder
	i := start
	for i < len(path) {
		c := path[i]
		if c == '.' || c == '/' || c == '[' {
			break
		}
		if c == '\\' {
			if i+1 >= len(path) {
				return yamlPathSegment{}, 0, false
			}
			sb.WriteByte(path[i+1])
			i += 2

			continue
		}
		sb.WriteByte(c)
		i++
	}

	if sb.Len() == 0 {
		return yamlPathSegment{}, 0, false
	}

	return yamlPathSegment{key: sb.String()}, i, true
}

func lookupYAMLPath(data map[string]any, key string) (any, bool) {
	segs, ok := parseYAMLPath(key)
	if !ok {
		return nil, false
	}

	var cur any = data
	for _, seg := range segs {
		if cur == nil {
			return nil, false
		}
		if seg.isIndex {
			next, ok := indexYAMLSlice(cur, seg.index)
			if !ok {
				return nil, false
			}
			cur = next

			continue
		}

		switch m := cur.(type) {
		case map[string]any:
			v, found := m[seg.key]
			if !found {
				return nil, false
			}
			cur = v
		case map[string]string:
			v, found := m[seg.key]
			if !found {
				return nil, false
			}
			cur = v
		case map[any]any:
			v, found := m[seg.key]
			if !found {
				return nil, false
			}
			cur = v
		default:
			idx, err := strconv.Atoi(seg.key)
			if err != nil || idx < 0 {
				return nil, false
			}
			next, ok := indexYAMLSlice(cur, idx)
			if !ok {
				return nil, false
			}
			cur = next
		}
	}

	if cur == nil {
		return nil, false
	}

	return cur, true
}

func indexYAMLSlice(v any, idx int) (any, bool) {
	if idx < 0 {
		return nil, false
	}
	switch s := v.(type) {
	case []any:
		if idx >= len(s) {
			return nil, false
		}

		return s[idx], true
	case []string:
		if idx >= len(s) {
			return nil, false
		}

		return s[idx], true
	case []int:
		if idx >= len(s) {
			return nil, false
		}

		return s[idx], true
	default:
		return nil, false
	}
}

// Values returns all values for a given key.
// Since YAML keys are unique, this is equivalent to Get.
func (y *YAML) Values(key string) ([]string, bool) {
	data, found := y.Get(key)

	return []string{data}, found
}

// Set sets a key to a given value.
func (y *YAML) Set(key string, value any) error {
	valNode, err := encodeValueToYAMLNode(value)
	if err != nil {
		return fmt.Errorf("failed to encode YAML value for key %q: %w", key, err)
	}

	if y.data == nil {
		y.data = make(map[string]any, 1)
	}

	y.data[key] = value
	y.setDocKey(key, valNode)

	return nil
}

func (y *YAML) setDocKey(key string, valNode *yaml.Node) {
	if y.doc == nil || len(y.doc.Content) != 1 || y.doc.Content[0].Kind != yaml.MappingNode {
		return
	}

	m := y.doc.Content[0]
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = valNode

			return
		}
	}

	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		valNode,
	)
}

func encodeValueToYAMLNode(value any) (*yaml.Node, error) {
	var (
		node      yaml.Node
		encodeErr error
	)

	func() {
		defer func() {
			if r := recover(); r != nil {
				encodeErr = fmt.Errorf("panic while encoding YAML value: %v", r)
			}
		}()

		encodeErr = node.Encode(value)
	}()

	if encodeErr != nil {
		return nil, encodeErr
	}

	return &node, nil
}

// Ref returns a reference in case the password is of the form
// gopass://ref, which references another secret in the store.
func (y *YAML) Ref() (string, bool) {
	if after, ok := strings.CutPrefix(y.password, gopassRef); ok {
		return after, true
	}

	return "", false
}

// Add is not supported for YAML secrets, as keys must be unique.
func (y *YAML) Add(key string, value any) error {
	return ErrNotSupported
}

// Del removes a single key from the YAML data.
func (y *YAML) Del(key string) bool {
	_, found := y.data[key]

	delete(y.data, key)
	y.delDocKey(key)

	return found
}

func (y *YAML) delDocKey(key string) {
	if y.doc == nil || len(y.doc.Content) != 1 || y.doc.Content[0].Kind != yaml.MappingNode {
		return
	}

	m := y.doc.Content[0]
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)

			return
		}
	}
}

// ParseYAML will try to parse a YAML secret from a byte slice.
func ParseYAML(in []byte) (*YAML, error) {
	y := &YAML{
		data: make(map[string]any, 10),
	}

	debug.V(3).Log("Parsing %q", out.Secret(in))

	r := bufio.NewReader(bytes.NewReader(in))

	line, err := r.ReadString('\n')
	if err != nil {
		return nil, fmt.Errorf("failed to read line: %w", err)
	}

	line = strings.TrimRight(line, "\r\n")

	if line != "---" {
		y.password = line

		body, err := parseBody(r)
		if err != nil {
			return nil, fmt.Errorf("failed to parseBody: %w", err)
		}

		y.body = body
	}

	dec := yaml.NewDecoder(r)

	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return y, nil
		}

		return nil, fmt.Errorf("failed to decode YAML secret: %w", err)
	}

	// Reject multi-document YAML instead of silently discarding trailing documents.
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("failed to decode YAML secret: multi-document YAML is not supported")
	}

	if doc.Kind == 0 {
		return y, nil
	}

	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, fmt.Errorf("failed to decode YAML secret: invalid YAML document")
	}

	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return y, nil
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("failed to decode YAML secret: root node must be a mapping")
	}

	m, err := yamlMappingToMap(root, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to decode YAML secret: %w", err)
	}

	y.data = m
	y.doc = &doc

	return y, nil
}

func yamlMappingToMap(n *yaml.Node, depth int) (map[string]any, error) {
	if depth > maxYAMLDepth {
		return nil, fmt.Errorf("maximum YAML nesting depth exceeded")
	}

	m := make(map[string]any, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		kNode := n.Content[i]
		vNode := n.Content[i+1]
		if kNode.Kind == yaml.AliasNode && kNode.Alias != nil {
			kNode = kNode.Alias
		}
		if kNode.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("non-scalar YAML mapping key is not supported")
		}
		val, err := yamlNodeToValue(vNode, depth+1)
		if err != nil {
			return nil, err
		}
		m[kNode.Value] = val
	}

	return m, nil
}

func yamlNodeToValue(n *yaml.Node, depth int) (any, error) {
	if depth > maxYAMLDepth {
		return nil, fmt.Errorf("maximum YAML nesting depth exceeded")
	}

	switch n.Kind {
	case yaml.AliasNode:
		if n.Alias == nil {
			return "", nil
		}

		return yamlNodeToValue(n.Alias, depth+1)
	case yaml.ScalarNode:
		if n.Tag == "!!null" {
			return "", nil
		}

		return n.Value, nil
	case yaml.MappingNode:
		return yamlMappingToMap(n, depth)
	case yaml.SequenceNode:
		s := make([]any, 0, len(n.Content))
		for _, item := range n.Content {
			val, err := yamlNodeToValue(item, depth+1)
			if err != nil {
				return nil, err
			}
			s = append(s, val)
		}

		return s, nil
	case yaml.DocumentNode:
		if len(n.Content) == 1 {
			return yamlNodeToValue(n.Content[0], depth+1)
		}

		return "", nil
	default:
		return "", nil
	}
}

// Body returns the body of the secret.
func (y *YAML) Body() string {
	return y.body
}

// Password returns the password.
func (y *YAML) Password() string {
	return y.password
}

// SetPassword updates the password. Passwords containing newline characters are
// rejected to prevent injecting lines into the body or YAML section.
func (y *YAML) SetPassword(v string) {
	if strings.ContainsAny(v, "\r\n") {
		debug.Log("rejecting password containing newline characters")

		return
	}

	y.password = v
}

func parseBody(r *bufio.Reader) (string, error) {
	var sb strings.Builder

	for {
		line, err := r.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", fmt.Errorf("failed to read line: %w", err)
		}

		if strings.TrimRight(line, "\r\n") == "---" {
			debug.V(2).Log("Beginning of YAML section detected")

			return sb.String(), nil
		}

		if errors.Is(err, io.EOF) {
			break
		}

		_, _ = sb.WriteString(line)
	}

	return "", ErrNoYAML
}

func encodeYAMLPayload(target any) ([]byte, error) {
	var (
		buf       bytes.Buffer
		encodeErr error
	)

	func() {
		defer func() {
			if r := recover(); r != nil {
				encodeErr = fmt.Errorf("panic while encoding YAML: %v", r)
			}
		}()

		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(target); err != nil {
			encodeErr = fmt.Errorf("failed to encode YAML: %w", err)

			return
		}
		if err := enc.Close(); err != nil {
			encodeErr = fmt.Errorf("failed to close YAML encoder: %w", err)
		}
	}()

	if encodeErr != nil {
		return nil, encodeErr
	}

	return buf.Bytes(), nil
}

// MarshalBinary serializes this secret to a byte slice, returning an error if
// YAML encoding fails or panics.
func (y *YAML) MarshalBinary() ([]byte, error) {
	buf := &bytes.Buffer{}
	buf.WriteString(y.password)

	if y.body != "" {
		buf.WriteString("\n")
		buf.WriteString(y.body)
	}

	if len(y.data) > 0 {
		var target any = y.data
		if y.doc != nil && len(y.doc.Content) == 1 {
			// The document holds the comments before and after the mapping.
			target = y.doc
		}

		yamlBytes, err := encodeYAMLPayload(target)
		if err != nil {
			return nil, err
		}

		if !strings.HasSuffix(y.body, "\n") {
			buf.WriteString("\n")
		}

		buf.WriteString("---\n")
		buf.Write(yamlBytes)
	}

	return buf.Bytes(), nil
}

// Bytes serializes this secret to a byte slice.
func (y *YAML) Bytes() []byte {
	b, err := y.MarshalBinary()
	if err != nil {
		debug.Log("failed to encode YAML: %s", err)

		return nil
	}

	return b
}

// Write appends the buffer to the secret's body.
func (y *YAML) Write(buf []byte) (int, error) {
	y.body += string(buf)

	return len(buf), nil
}

// SafeStr always returns "(elided)".
func (y *YAML) SafeStr() string {
	return "(elided)"
}
