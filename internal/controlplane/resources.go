package controlplane

import (
	"regexp"
	"strings"
)

// podScopedVerbs are kubectl verbs that operate on pods implicitly rather than
// naming a resource type as their first argument.
var podScopedVerbs = map[string]bool{
	"logs": true, "exec": true, "attach": true, "port-forward": true, "cp": true,
}

// pairVerbs take KEY=VALUE and KEY- arguments after their resources.
var pairVerbs = map[string]bool{"label": true, "annotate": true, "taint": true}

// commandResources lists the distinct resources a command names, in order. It
// is never empty: a command that names none checks "", which only a "*"
// pattern admits.
func commandResources(verb string, w argWords) []string {
	switch {
	case verb == "auth":
		return []string{firstType(w.positional)}
	case podScopedVerbs[verb]:
		return []string{"pods"}
	}
	res := argResources(dropPairs(verb, w.positional))
	if len(res) == 0 {
		res = []string{""}
	}
	for _, r := range w.refs {
		res = append(res, typedResources(r)...)
	}
	return distinct(res)
}

// firstType is the resource as kbridge read it before every resource was
// checked: the first positional word, without a "/name" suffix.
func firstType(words []string) string {
	if len(words) == 0 {
		return ""
	}
	typ, _, _ := strings.Cut(words[0], "/")
	return typ
}

// argResources reads kubectl's resource arguments. A first word without "/" is
// the TYPE and the words after it are names. Otherwise every TYPE/NAME word
// counts: kubectl refuses to mix the two forms, so a bare word after a typed
// one is a flag's value or makes kubectl fail.
func argResources(words []string) []string {
	if len(words) == 0 {
		return nil
	}
	if !strings.Contains(words[0], "/") {
		return []string{words[0]}
	}
	var out []string
	for _, w := range words {
		out = append(out, typedResources(w)...)
	}
	return out
}

// typeChars are the characters of every resource, kind, version and group
// name, so a TYPE with any other character cannot reach an object.
var typeChars = regexp.MustCompile(`^[A-Za-z0-9.,-]+$`)

// typedResources reads a TYPE/NAME word. A word kubectl cannot take as one
// (no "/" or more than one, an empty part, a TYPE no resource could have)
// yields nothing: kubectl refuses it before it reads any object.
func typedResources(word string) []string {
	typ, name, ok := strings.Cut(word, "/")
	if !ok || typ == "" || name == "" || strings.Contains(name, "/") || !typeChars.MatchString(typ) {
		return nil
	}
	return []string{typ}
}

// dropPairs removes the KEY=VALUE and KEY- words of a pair verb, as kubectl
// sorts them out of the resources before reading any.
func dropPairs(verb string, words []string) []string {
	if !pairVerbs[verb] {
		return words
	}
	var out []string
	for _, w := range words {
		if !isPair(w) {
			out = append(out, w)
		}
	}
	return out
}

// isPair is kubectl's own test (cmdutil.GetResourcesAndPairs), so no word
// kubectl reads as a resource is dropped.
func isPair(w string) bool {
	return (strings.Contains(w, "=") && w[0] != '=') || (strings.HasSuffix(w, "-") && w != "-")
}

func distinct(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range list {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
