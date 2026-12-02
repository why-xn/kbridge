package policy

import (
	"regexp"
	"slices"
	"strings"
)

// podScopedVerbs are kubectl verbs that operate on pods implicitly rather than
// naming a resource type as their first argument.
var podScopedVerbs = map[string]bool{
	"logs": true, "exec": true, "attach": true, "port-forward": true, "cp": true,
}

// nodeScopedVerbs operate on the nodes they name; drain also evicts their pods.
var nodeScopedVerbs = map[string]bool{"cordon": true, "uncordon": true}

// subcommands are the subcommands of verbs whose resource follows a
// subcommand. A subcommand not listed checks "", which only "*" admits.
var subcommands = map[string]map[string]bool{
	"rollout": {"status": true, "restart": true, "undo": true, "history": true, "pause": true, "resume": true},
	"set": {"image": true, "env": true, "resources": true, "selector": true, "serviceaccount": true,
		"sa": true, "subject": true},
}

// pairVerbs, and the "verb subcommand" pairs listed, take KEY=VALUE and KEY-
// arguments after their resources.
var pairVerbs = map[string]bool{"label": true, "annotate": true, "taint": true, "set image": true, "set env": true}

// builtinResources maps each Kubernetes built-in resource to the other names
// kubectl accepts for it: the singular and the short names, as compared with
// kubectl api-resources on Kubernetes v1.34 with kubectl v1.30. Kinds are the
// singular in another case.
var builtinResources = map[string][]string{
	"pods":                              {"pod", "po"},
	"services":                          {"service", "svc"},
	"deployments":                       {"deployment", "deploy"},
	"replicasets":                       {"replicaset", "rs"},
	"statefulsets":                      {"statefulset", "sts"},
	"daemonsets":                        {"daemonset", "ds"},
	"jobs":                              {"job"},
	"cronjobs":                          {"cronjob", "cj"},
	"configmaps":                        {"configmap", "cm"},
	"secrets":                           {"secret"},
	"namespaces":                        {"namespace", "ns"},
	"nodes":                             {"node", "no"},
	"persistentvolumeclaims":            {"persistentvolumeclaim", "pvc"},
	"persistentvolumes":                 {"persistentvolume", "pv"},
	"serviceaccounts":                   {"serviceaccount", "sa"},
	"endpoints":                         {"ep"},
	"endpointslices":                    {"endpointslice"},
	"events":                            {"event", "ev"},
	"ingresses":                         {"ingress", "ing"},
	"ingressclasses":                    {"ingressclass"},
	"networkpolicies":                   {"networkpolicy", "netpol"},
	"horizontalpodautoscalers":          {"horizontalpodautoscaler", "hpa"},
	"poddisruptionbudgets":              {"poddisruptionbudget", "pdb"},
	"storageclasses":                    {"storageclass", "sc"},
	"roles":                             {"role"},
	"rolebindings":                      {"rolebinding"},
	"clusterroles":                      {"clusterrole"},
	"clusterrolebindings":               {"clusterrolebinding"},
	"customresourcedefinitions":         {"customresourcedefinition", "crd", "crds"},
	"limitranges":                       {"limitrange", "limits"},
	"resourcequotas":                    {"resourcequota", "quota"},
	"replicationcontrollers":            {"replicationcontroller", "rc"},
	"certificatesigningrequests":        {"certificatesigningrequest", "csr"},
	"priorityclasses":                   {"priorityclass", "pc"},
	"leases":                            {"lease"},
	"componentstatuses":                 {"componentstatus", "cs"},
	"controllerrevisions":               {"controllerrevision"},
	"podtemplates":                      {"podtemplate"},
	"runtimeclasses":                    {"runtimeclass"},
	"volumeattachments":                 {"volumeattachment"},
	"csidrivers":                        {"csidriver"},
	"csinodes":                          {"csinode"},
	"mutatingwebhookconfigurations":     {"mutatingwebhookconfiguration"},
	"validatingwebhookconfigurations":   {"validatingwebhookconfiguration"},
	"apiservices":                       {"apiservice"},
	"ipaddresses":                       {"ipaddress", "ip"},
	"volumeattributesclasses":           {"volumeattributesclass", "vac"},
	"validatingadmissionpolicies":       {"validatingadmissionpolicy"},
	"validatingadmissionpolicybindings": {"validatingadmissionpolicybinding"},
	"flowschemas":                       {"flowschema"},
	"prioritylevelconfigurations":       {"prioritylevelconfiguration"},
	"servicecidrs":                      {"servicecidr"},
	"resourceclaims":                    {"resourceclaim"},
	"resourceclaimtemplates":            {"resourceclaimtemplate"},
	"resourceslices":                    {"resourceslice"},
	"deviceclasses":                     {"deviceclass"},
	"csistoragecapacities":              {"csistoragecapacity"},
	"bindings":                          {"binding"},
	"tokenreviews":                      {"tokenreview"},
	"subjectaccessreviews":              {"subjectaccessreview"},
	"selfsubjectaccessreviews":          {"selfsubjectaccessreview"},
	"selfsubjectrulesreviews":           {"selfsubjectrulesreview"},
	"localsubjectaccessreviews":         {"localsubjectaccessreview"},
	"selfsubjectreviews":                {"selfsubjectreview"},
}

// resourceNames maps every lowercased spelling in builtinResources to its plural.
var resourceNames = func() map[string]string {
	m := map[string]string{}
	for plural, aliases := range builtinResources {
		m[plural] = plural
		for _, a := range aliases {
			m[a] = plural
		}
	}
	return m
}()

// canonicalResource is the plural of a built-in resource, matched without
// case. Any other word (a custom resource, a dotted name, "all", a pattern) is
// returned as typed: kbridge never guesses what it names.
func canonicalResource(word string) string {
	if plural, ok := resourceNames[strings.ToLower(word)]; ok {
		return plural
	}
	return word
}

// commandResources lists the distinct resources a command names or makes
// kubectl touch, in order, by their canonical names. It is never empty.
func commandResources(verb string, w argWords) []string {
	var res []string
	switch {
	case verb == "auth" && firstType(w.positional) == "reconcile": // writes the RBAC objects of its manifest
		return []string{""}
	case verb == "auth":
		return []string{firstType(w.positional)}
	case verb == "cluster-info": // its words are subcommands; dump is checked in every namespace
		return []string{""}
	case podScopedVerbs[verb] || verb == "run":
		res = []string{"pods"}
	case verb == "drain": // evicts the node's pods
		res = []string{"nodes", "pods"}
	case nodeScopedVerbs[verb]:
		res = []string{"nodes"}
	default:
		res = argumentResources(verb, w)
	}
	return distinct(append(res, impliedResources(verb, w)...))
}

// argumentResources reads the resources from a command's words. A command that
// names none checks "", which only a "*" pattern admits.
func argumentResources(verb string, w argWords) []string {
	res := namedResources(verb, w.positional)
	if len(res) == 0 {
		res = append(res, "")
	}
	for _, r := range w.refs {
		res = append(res, refResources(r)...)
	}
	return res
}

// impliedResources are the objects a command creates or reads besides the ones
// it names. A flag counts whenever it is given, even as =false: fail closed.
func impliedResources(verb string, w argWords) []string {
	switch {
	case verb == "expose", verb == "run" && slices.Contains(w.flags, "--expose"):
		return []string{"services"}
	case verb == "autoscale":
		return []string{"horizontalpodautoscalers"}
	case verb == "set" && len(w.positional) > 0 && w.positional[0] == "env" && slices.Contains(w.flags, "--resolve"):
		return []string{"secrets", "configmaps"} // prints the values the env refers to
	}
	return nil
}

// namedResources reads the resources from the positional words, after the
// subcommand for verbs that take one.
func namedResources(verb string, words []string) []string {
	switch {
	case verb == "top":
		return topResource(words)
	case verb == "certificate":
		if len(words) > 0 && (words[0] == "approve" || words[0] == "deny") {
			return []string{"certificatesigningrequests"}
		}
		return nil
	case verb == "debug":
		return debugResource(words)
	case subcommands[verb] != nil:
		if len(words) == 0 || !subcommands[verb][words[0]] {
			return nil
		}
		return argResources(dropPairs(verb+" "+words[0], words[1:]))
	}
	return argResources(dropPairs(verb, words))
}

// topResource is pods or nodes, from "top pod" or "top node".
func topResource(words []string) []string {
	if len(words) > 0 {
		if r := canonicalResource(words[0]); r == "pods" || r == "nodes" {
			return []string{r}
		}
	}
	return nil
}

// debugResource is what kubectl debug's one argument names (NAME is a pod),
// and pods: debug creates a pod, or adds a container to one.
func debugResource(words []string) []string {
	if len(words) == 0 {
		return nil
	}
	return append(typedResources(words[0]), "pods")
}

// refResources reads a flag value that may name objects: a TYPE/NAME, or a
// bare word every part of which is a built-in resource name. Any other word is
// taken for the flag's value only, as the flag rules always have.
func refResources(word string) []string {
	if strings.Contains(word, "/") {
		return typedResources(word)
	}
	for _, part := range strings.Split(word, ",") {
		if _, ok := resourceNames[strings.ToLower(part)]; !ok {
			return nil
		}
	}
	return splitTypes(word)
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
		return splitTypes(words[0])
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
	return splitTypes(typ)
}

// splitTypes canonicalises each type of a comma list such as "pods,svc".
func splitTypes(types string) []string {
	var out []string
	for _, t := range strings.Split(types, ",") {
		out = append(out, canonicalResource(t))
	}
	return out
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

// kindResource is the resource a manifest object's kind names, matched the way
// a rule is: a built-in by its kind (the lower-cased kind is its singular), any
// other kind by the lower-cased kind's plural, with names, the other spellings a
// rule may list it under: the singular, and both with the apiVersion's group.
func kindResource(kind, apiVersion string) (resource string, names []string) {
	k := strings.ToLower(kind)
	if p, ok := resourceNames[k]; ok && (p == k || builtinResources[p][0] == k) {
		return p, nil
	}
	if k == "" {
		return "", nil
	}
	plural := guessPlural(k)
	names = []string{k, plural}
	if group, _, ok := strings.Cut(apiVersion, "/"); ok && group != "" {
		names = append(names, k+"."+group, plural+"."+group)
	}
	return plural, names
}

// guessPlural is the English plural of a lower-cased kind, as a CRD names it:
// widget/widgets, policy/policies, gateway/gateways, ingress/ingresses.
func guessPlural(k string) string {
	switch {
	case strings.HasSuffix(k, "s") || strings.HasSuffix(k, "x") || strings.HasSuffix(k, "z") ||
		strings.HasSuffix(k, "ch") || strings.HasSuffix(k, "sh"):
		return k + "es"
	case strings.HasSuffix(k, "y") && len(k) > 1 && !strings.ContainsRune("aeiou", rune(k[len(k)-2])):
		return k[:len(k)-1] + "ies"
	}
	return k + "s"
}

// clusterScoped are the built-in resources that live in no namespace.
var clusterScoped = map[string]bool{
	"namespaces": true, "nodes": true, "persistentvolumes": true, "clusterroles": true, "clusterrolebindings": true,
	"customresourcedefinitions": true, "storageclasses": true, "ingressclasses": true, "priorityclasses": true,
	"csidrivers": true, "csinodes": true, "volumeattachments": true, "runtimeclasses": true,
	"mutatingwebhookconfigurations": true, "validatingwebhookconfigurations": true, "apiservices": true,
	"certificatesigningrequests": true, "componentstatuses": true, "flowschemas": true,
	"prioritylevelconfigurations": true, "validatingadmissionpolicies": true, "validatingadmissionpolicybindings": true,
	"ipaddresses": true, "servicecidrs": true, "volumeattributesclasses": true, "deviceclasses": true,
	"resourceslices": true, "tokenreviews": true, "subjectaccessreviews": true, "selfsubjectaccessreviews": true,
	"selfsubjectrulesreviews": true, "selfsubjectreviews": true,
}

// BuiltinResource is the plural of a built-in resource's name, matched without
// case, and whether word is one.
func BuiltinResource(word string) (string, bool) {
	plural, ok := resourceNames[strings.ToLower(word)]
	return plural, ok
}
