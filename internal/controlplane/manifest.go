package controlplane

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/why-xn/kbridge/internal/kubeargs"
	"gopkg.in/yaml.v3"
)

// forwardManifest replaces a manifest kubectl reads from stdin with kbridge's
// own serialisation of the objects it parsed, one YAML document per object, so
// kubectl acts on exactly the objects the policy checks: two parsers reading
// the same bytes could disagree about which objects and namespaces they hold.
// Stdin kubectl does not read is left alone (exec -i passes it to a container).
func forwardManifest(req *ExecRequest) error {
	if req.Stdin == "" || kubeargs.StdinManifest(req.Command) == kubeargs.StdinUnread {
		return nil
	}
	objs, err := manifestObjects([]byte(req.Stdin))
	if err != nil {
		return err
	}
	out, err := encodeObjects(objs)
	if err != nil {
		return err
	}
	req.Stdin = out
	return nil
}

// manifestObjects parses stdin strictly into the objects kubectl acts on: each
// document's object, or, for an object with an items field (whatever its
// kind), its items, recursively. Empty documents are skipped. It refuses what
// another YAML parser could read differently.
func manifestObjects(stdin []byte) ([]*yaml.Node, error) {
	if loc := tagDirective.FindIndex(stdin); loc != nil {
		line := bytes.Count(stdin[:loc[0]], []byte("\n")) + 1
		return nil, fmt.Errorf("the manifest on stdin, line %d: a %%TAG directive; write plain values, without YAML tags", line)
	}
	if bytes.HasPrefix(stdin, []byte("\xff\xfe")) || bytes.HasPrefix(stdin, []byte("\xfe\xff")) {
		return nil, fmt.Errorf("the manifest on stdin is UTF-16; write it as UTF-8")
	}
	input := jsonSlashes(stdin)
	src := newSource(input)
	dec := yaml.NewDecoder(bytes.NewReader(input))
	var objs []*yaml.Node
	for doc := 1; ; doc++ {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			return objs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("the manifest on stdin cannot be read (document %d: %v); send one object per YAML or JSON document, separated by ---%s", doc, err, slashHint(stdin))
		}
		if len(n.Content) == 0 || n.Content[0].Tag == "!!null" {
			continue
		}
		found, err := documentObjects(n.Content[0], src)
		if err != nil {
			return nil, fmt.Errorf("the manifest on stdin, document %d: %w", doc, err)
		}
		objs = append(objs, found...)
	}
}

// documentObjects checks one document's keys, then lists its objects, each of
// which must not alias an anchor outside itself, since it is sent on its own.
func documentObjects(root *yaml.Node, src source) ([]*yaml.Node, error) {
	if err := checkKeys(root, src); err != nil {
		return nil, err
	}
	objs, err := objectsOf(root)
	if err != nil {
		return nil, err
	}
	for _, o := range objs {
		if err := checkAliasesInside(o); err != nil {
			return nil, err
		}
	}
	return objs, nil
}

func nodeErr(n *yaml.Node, format string, a ...any) error {
	return fmt.Errorf("line %d: %s", n.Line, fmt.Sprintf(format, a...))
}

// tagDirective is a %TAG directive line.
var tagDirective = regexp.MustCompile(`(?m)^%TAG[ \t]`)

// checkKeys refuses an explicit tag on any key or value (kubectl's parser
// decodes a tagged key, so !!binary bmFtZXNwYWNl is its namespace key), and a
// mapping key that is not a plain value or appears twice: YAML forbids it, and
// parsers keep different copies.
func checkKeys(n *yaml.Node, src source) error {
	if n.Style&yaml.TaggedStyle != 0 {
		return nodeErr(n, "an explicit tag (%s); write the plain value, without a YAML tag", n.Tag)
	}
	if n.Kind != yaml.AliasNode && src.nonSpecificTag(n) {
		return nodeErr(n, "an explicit tag (!); write the plain value, without a YAML tag")
	}
	if n.Kind == yaml.AliasNode {
		return nil // its anchor is checked where it is written
	}
	seen := map[string]bool{}
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			if c.Kind != yaml.ScalarNode {
				return nodeErr(c, "a mapping key is not a plain value")
			}
			if seen[c.Value] {
				return nodeErr(c, "the key %q twice in one mapping; YAML forbids duplicate keys, remove one", c.Value)
			}
			seen[c.Value] = true
		}
		if err := checkKeys(c, src); err != nil {
			return err
		}
	}
	return nil
}

// source is the manifest text, to see what yaml.v3 keeps no trace of: it
// drops the non-specific tag !, though kubectl's parser reads "! yes" as the
// string "yes".
type source struct {
	text  []byte
	lines []int // the byte offset where each line starts
}

func newSource(b []byte) source {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")) // node columns do not count a BOM
	lines := []int{0}
	for i, c := range b {
		if c == '\n' {
			lines = append(lines, i+1)
		}
	}
	return source{b, lines}
}

// nonSpecificTag reports whether n is written with a tag after any anchor; a
// node's position is its first property, so the check is exact.
func (s source) nonSpecificTag(n *yaml.Node) bool {
	rest := s.at(n.Line, n.Column)
	if bytes.HasPrefix(rest, []byte("&")) {
		end := bytes.IndexAny(rest, " \t\r\n")
		if end < 0 {
			return false
		}
		rest = bytes.TrimLeft(rest[end:], " \t\r\n")
	}
	return bytes.HasPrefix(rest, []byte("!"))
}

// at returns the text from line and column (1-based, the column in runes).
func (s source) at(line, col int) []byte {
	if line < 1 || line > len(s.lines) {
		return nil
	}
	rest := s.text[s.lines[line-1]:]
	for i := 1; i < col && len(rest) > 0; i++ {
		_, size := utf8.DecodeRune(rest)
		rest = rest[size:]
	}
	return rest
}

// objectsOf returns the objects n stands for: n itself, or its items.
func objectsOf(n *yaml.Node) ([]*yaml.Node, error) {
	if n.Kind != yaml.MappingNode {
		return nil, nodeErr(n, "a document or list item is not an object")
	}
	if err := checkObjectFields(n); err != nil {
		return nil, err
	}
	items := field(n, "items")
	switch {
	case items == nil:
		return []*yaml.Node{n}, nil
	case items.Tag == "!!null":
		return nil, nil
	case items.Kind != yaml.SequenceNode:
		return nil, nodeErr(items, "items is not a list")
	}
	var out []*yaml.Node
	for _, item := range items.Content {
		objs, err := objectsOf(item)
		if err != nil {
			return nil, err
		}
		out = append(out, objs...)
	}
	return out, nil
}

// checkObjectFields refuses kind, metadata, its name and namespace, and items
// written through a merge key or an alias, and a namespace not written as a
// plain namespace name: those are where two parsers could disagree.
func checkObjectFields(n *yaml.Node) error {
	if err := plainFields(n, "kind", "metadata", "items"); err != nil {
		return err
	}
	meta := field(n, "metadata")
	if meta == nil || meta.Tag == "!!null" {
		return nil
	}
	if meta.Kind != yaml.MappingNode {
		return nodeErr(meta, "metadata is not a mapping")
	}
	if err := plainFields(meta, "name", "namespace"); err != nil {
		return err
	}
	return checkNamespace(field(meta, "namespace"))
}

// plainFields refuses a merge key in n and an alias as the value of keys.
func plainFields(n *yaml.Node, keys ...string) error {
	if field(n, "<<") != nil {
		return nodeErr(n, "a merge key (<<) where kind, metadata or items could come from; write them out")
	}
	for _, k := range keys {
		if v := field(n, k); v != nil && v.Kind == yaml.AliasNode {
			return nodeErr(v, "%s is an alias; write it out", k)
		}
	}
	return nil
}

// namespaceName is a Kubernetes namespace name (a DNS-1123 label).
var namespaceName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// yaml11Words are plain words that YAML 1.1 parsers, kubectl's among them,
// read as booleans although YAML 1.2 reads them as strings.
var yaml11Words = map[string]bool{"y": true, "n": true, "yes": true, "no": true, "on": true, "off": true}

// checkNamespace accepts a namespace both parsers read as the same string:
// null or "" (none), or a namespace name, quoted if it is a YAML 1.1 word.
func checkNamespace(ns *yaml.Node) error {
	if ns == nil || ns.Tag == "!!null" {
		return nil
	}
	quoted := ns.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0
	ok := ns.Kind == yaml.ScalarNode && ns.Tag == "!!str" && ns.Style&yaml.TaggedStyle == 0 &&
		((quoted && ns.Value == "") || (namespaceName.MatchString(ns.Value) && (quoted || !yaml11Words[ns.Value])))
	if !ok {
		return nodeErr(ns, "metadata.namespace must be a namespace name written as plain text or in quotes")
	}
	return nil
}

// field returns the value of key in mapping n, or nil.
func field(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// checkAliasesInside refuses an alias in o whose anchor is outside o.
func checkAliasesInside(o *yaml.Node) error {
	inside := map[*yaml.Node]bool{}
	var aliases []*yaml.Node
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		inside[n] = true
		if n.Kind == yaml.AliasNode {
			aliases = append(aliases, n)
			return
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(o)
	for _, a := range aliases {
		if !inside[a.Alias] {
			return nodeErr(a, "an alias refers to an anchor outside its object; each object is sent on its own")
		}
	}
	return nil
}

// objectNamespace is the namespace an object names, "" for none. The object
// came from manifestObjects, so the field is a checked string or absent.
func objectNamespace(o *yaml.Node) string {
	if ns := field(field(o, "metadata"), "namespace"); ns != nil && ns.Tag == "!!str" {
		return ns.Value
	}
	return ""
}

// encodeObjects writes each object as its own block-style YAML document,
// keeping every scalar's text and style. Comments are dropped, a merge key is
// written as a plain <<, and the root is never a flow mapping, which kubectl
// would take for JSON.
func encodeObjects(objs []*yaml.Node) (string, error) {
	if len(objs) == 0 {
		return "", nil // kubectl reports that no objects were passed
	}
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	for _, o := range objs {
		tidy(o)
		o.Style &^= yaml.FlowStyle
		if err := enc.Encode(o); err != nil {
			return "", fmt.Errorf("writing the manifest for kubectl: %w", err)
		}
	}
	if err := enc.Close(); err != nil {
		return "", fmt.Errorf("writing the manifest for kubectl: %w", err)
	}
	return b.String(), nil
}

// jsonSlashes rewrites JSON's \/ escape, which yaml.v3 does not know, as /,
// when stdin is a stream of JSON values, so every " delimits a JSON string.
func jsonSlashes(in []byte) []byte {
	if !bytes.Contains(in, []byte(`\/`)) || !jsonStream(in) {
		return in
	}
	out := make([]byte, 0, len(in))
	inString := false
	for i := 0; i < len(in); i++ {
		c := in[i]
		if inString && c == '\\' && i+1 < len(in) {
			if in[i+1] == '/' {
				out = append(out, '/')
			} else {
				out = append(out, c, in[i+1])
			}
			i++
			continue
		}
		if c == '"' {
			inString = !inString
		}
		out = append(out, c)
	}
	return out
}

// slashHint explains a \/ escape the parser refused (in YAML, or in JSON that
// jsonSlashes could not rewrite).
func slashHint(stdin []byte) string {
	if bytes.Contains(stdin, []byte(`\/`)) {
		return `; write the escape \/ as /`
	}
	return ""
}

// jsonStream reports whether in is one or more JSON values and nothing else.
func jsonStream(in []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(in))
	for n := 0; ; n++ {
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return errors.Is(err, io.EOF) && n > 0
		}
	}
}

// tidy drops comments and writes merge keys as a plain <<.
func tidy(n *yaml.Node) {
	n.HeadComment, n.LineComment, n.FootComment = "", "", ""
	if n.Kind == yaml.ScalarNode && n.Tag == "!!merge" {
		n.Tag = ""
	}
	if n.Kind == yaml.AliasNode {
		return
	}
	for _, c := range n.Content {
		tidy(c)
	}
}
