// Package policy is the authorization domain for kbridge: it maps a kubectl
// command to an AccessRequest, decides whether a subject may run it, and applies
// guardrails that block or gate dangerous commands. It has no transport or
// storage dependencies so the CLI can evaluate a policy file offline.
package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"gopkg.in/yaml.v3"
)

// Rule grants a set of verbs on resources within clusters/namespaces.
// Each field is a list of glob patterns ('*' wildcard); a request must match at
// least one entry in every field.
type Rule struct {
	Clusters   []string `yaml:"clusters" json:"clusters"`
	Namespaces []string `yaml:"namespaces" json:"namespaces"`
	Resources  []string `yaml:"resources" json:"resources"`
	Verbs      []string `yaml:"verbs" json:"verbs"`
}

// Role is a named collection of rules.
type Role struct {
	Name          string          `yaml:"name"`
	Rules         []Rule          `yaml:"rules"`
	ClusterAccess []ClusterAccess `yaml:"clusterAccess"`
}

// Binding maps a subject (matched against the JWT email, may contain
// wildcards) to one or more role names.
type Binding struct {
	Subject string   `yaml:"subject"`
	Roles   []string `yaml:"roles"`
}

// Policy is a parsed authorization document: role rules say what a subject may
// do, and guardrails carve dangerous commands back out of what they grant.
type Policy struct {
	Default    string      `yaml:"default"`
	Roles      []Role      `yaml:"roles"`
	Bindings   []Binding   `yaml:"bindings"`
	Guardrails []Guardrail `yaml:"guardrails"`

	// version and loadedAt are set when the engine loads the file.
	version  string
	loadedAt time.Time
}

// allows reports whether the rule grants the requested access.
func (r Rule) allows(req AccessRequest) bool {
	return anyMatch(r.Clusters, req.Cluster) &&
		anyMatch(r.Namespaces, req.Namespace) &&
		(anyResource(r.Resources, req.Resource) || anyName(r.Resources, req.Names)) &&
		anyVerb(r.Verbs, req.Verb)
}

// rolesFor returns the role names that apply to subject: every binding whose
// subject pattern matches, or the default role when no binding matches.
func (p *Policy) rolesFor(subject string) []string {
	var roles []string
	matched := false
	for _, b := range p.Bindings {
		if subjectMatches(b.Subject, subject) {
			roles = append(roles, b.Roles...)
			matched = true
		}
	}
	if !matched && p.Default != "" {
		roles = append(roles, p.Default)
	}
	return roles
}

// subjectMatches compares a binding subject with a user's email ignoring
// case: an email names one account whatever its case. Only the match ignores
// case; the email is used as stored everywhere else.
func subjectMatches(pattern, email string) bool {
	return MatchPattern(strings.ToLower(pattern), strings.ToLower(email))
}

// allows reports whether subject may perform req under this policy.
func (p *Policy) allows(subject string, req AccessRequest) bool {
	active := make(map[string]bool)
	for _, name := range p.rolesFor(subject) {
		active[name] = true
	}
	for _, role := range p.Roles {
		if !active[role.Name] {
			continue
		}
		for _, rule := range role.Rules {
			if rule.allows(req) || (req.orientation() && len(ruleClusters(rule, []string{req.Cluster})) > 0) {
				return true
			}
		}
	}
	return false
}

// Parse parses and validates a YAML policy document.
func Parse(data []byte) (*Policy, error) {
	var p Policy
	if err := yaml.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("parsing policy: %w", err)
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// validate checks that role names are unique, that all referenced roles
// (bindings and default) are defined, and that guardrails are well-formed.
func (p *Policy) validate() error {
	defined := make(map[string]bool, len(p.Roles))
	for _, r := range p.Roles {
		if r.Name == "" {
			return fmt.Errorf("policy role missing name")
		}
		if defined[r.Name] {
			return fmt.Errorf("duplicate policy role %q", r.Name)
		}
		defined[r.Name] = true
		if err := validateClusterAccess(r); err != nil {
			return err
		}
	}
	for _, b := range p.Bindings {
		for _, name := range b.Roles {
			if !defined[name] {
				return fmt.Errorf("binding for %q references unknown role %q", b.Subject, name)
			}
		}
	}
	if p.Default != "" && !defined[p.Default] {
		return fmt.Errorf("default references unknown role %q", p.Default)
	}
	if err := validateBindingNames(p); err != nil {
		return err
	}
	return p.validateGuardrails()
}

func anyMatch(patterns []string, value string) bool {
	for _, p := range patterns {
		if MatchPattern(p, value) {
			return true
		}
	}
	return false
}

// anyResource matches resource, already canonical, against each pattern by its
// canonical name, so a rule listing "deploy" admits "deployments". The policy
// file is left as written.
func anyResource(patterns []string, resource string) bool {
	for _, p := range patterns {
		if MatchPattern(canonicalResource(p), resource) {
			return true
		}
	}
	return false
}

// anyName reports whether a pattern matches one of names as written: the other
// spellings of a custom kind's resource, which canonicalResource does not know.
func anyName(patterns, names []string) bool {
	for _, n := range names {
		if anyMatch(patterns, n) {
			return true
		}
	}
	return false
}

func anyVerb(verbs []string, verb string) bool {
	for _, v := range verbs {
		if v == "*" || strings.EqualFold(strings.TrimSpace(v), verb) {
			return true
		}
	}
	return false
}

// Engine holds the active policy and supports lock-free hot-swapping.
type Engine struct {
	current atomic.Pointer[Policy]
	loaded  atomic.Pointer[[sha256.Size]byte] // hash of the content current came from
	path    string
}

// NewEngineFromFile loads a policy from path into a new engine.
func NewEngineFromFile(path string) (*Engine, error) {
	policy, hash, err := loadPolicyFile(path)
	if err != nil {
		return nil, err
	}
	e := &Engine{path: path}
	e.current.Store(policy)
	e.loaded.Store(&hash)
	return e, nil
}

// NewEngine returns an engine serving an already-parsed policy. The engine has
// no file backing it, so Reload and Watch are no-ops for it.
func NewEngine(p *Policy) *Engine {
	e := &Engine{}
	e.current.Store(p)
	return e
}

// NewEngineFromBytes parses a policy document and returns an engine serving it.
func NewEngineFromBytes(data []byte) (*Engine, error) {
	p, err := Parse(data)
	if err != nil {
		return nil, err
	}
	return NewEngine(p), nil
}

// loadPolicyFile parses the file and returns the hash of the bytes it parsed.
func loadPolicyFile(path string) (*Policy, [sha256.Size]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, [sha256.Size]byte{}, fmt.Errorf("reading policy file: %w", err)
	}
	p, err := Parse(data)
	sum := sha256.Sum256(data)
	if err == nil {
		p.version, p.loadedAt = hex.EncodeToString(sum[:4]), time.Now().UTC()
	}
	return p, sum, err
}

// Allows reports whether subject may perform req under the current policy.
func (e *Engine) Allows(subject string, req AccessRequest) bool {
	return e.current.Load().allows(subject, req)
}

// Reload re-reads the policy file and atomically swaps it in. On error the
// current policy is left unchanged.
func (e *Engine) Reload() error {
	if e.path == "" {
		return nil
	}
	policy, hash, err := loadPolicyFile(e.path)
	if err != nil {
		return err
	}
	e.current.Store(policy)
	e.loaded.Store(&hash)
	return nil
}

// policyPollInterval is how often Watch re-reads the policy file. Kubelet
// updates a ConfigMap mount by swapping a "..data" symlink, which fsnotify on
// the directory reports under that name rather than the policy file's.
var policyPollInterval = 10 * time.Second

// Watch reloads the policy whenever its file changes, until stop is closed:
// on a filesystem event for the file, and when a poll finds new content.
// Reload failures are logged and the previous policy is kept. An engine with
// no file behind it has nothing to watch.
func (e *Engine) Watch(stop <-chan struct{}) {
	if e.path == "" {
		return
	}
	watcher := e.watchDir()
	interval := policyPollInterval
	go func() {
		var events <-chan fsnotify.Event
		var errs <-chan error
		if watcher != nil {
			defer watcher.Close()
			events, errs = watcher.Events, watcher.Errors
		}
		e.watchLoop(events, errs, stop, interval)
	}()
}

// watchDir watches the file's directory so editor rename/replace writes are
// seen. It returns nil when events are unavailable; polling still runs.
func (e *Engine) watchDir() *fsnotify.Watcher {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		log.Printf("rbac file events disabled, polling only: %v", err)
		return nil
	}
	if err := watcher.Add(filepath.Dir(e.path)); err != nil {
		log.Printf("rbac file events disabled, polling only: %v", err)
		watcher.Close()
		return nil
	}
	return watcher
}

func (e *Engine) watchLoop(events <-chan fsnotify.Event, errs <-chan error, stop <-chan struct{}, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	target := filepath.Clean(e.path)
	// Start from what was loaded, not from the file as it is now: a change
	// made between the load and this goroutine starting must still be seen.
	last := *e.loaded.Load()
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				return
			}
			if filepath.Clean(ev.Name) == target {
				last = e.reloadAndLog()
			}
		case <-ticker.C:
			if fileHash(e.path) != last {
				last = e.reloadAndLog()
			}
		case err, ok := <-errs:
			if !ok {
				return
			}
			log.Printf("rbac watch error: %v", err)
		case <-stop:
			return
		}
	}
}

// reloadAndLog reloads the policy and returns the hash of the content it read.
func (e *Engine) reloadAndLog() [sha256.Size]byte {
	h := fileHash(e.path)
	if err := e.Reload(); err != nil {
		log.Printf("rbac reload failed, keeping previous policy: %v", err)
	} else {
		log.Printf("rbac policy reloaded from %s", e.path)
	}
	return h
}

// fileHash returns the SHA-256 of the file, or the zero hash if unreadable.
func fileHash(path string) [sha256.Size]byte {
	data, err := os.ReadFile(path)
	if err != nil {
		return [sha256.Size]byte{}
	}
	return sha256.Sum256(data)
}

// NoPolicyVersion is the version served when no RBAC policy is loaded.
const NoPolicyVersion = "none"

// View is the loaded policy as the admin API shows it.
type View struct {
	Version  string     `json:"version"`
	LoadedAt *time.Time `json:"loaded_at,omitempty"`
	Default  string     `json:"default"`
	Roles    []RoleView `json:"roles"`
}

// RoleView is one role with the binding subjects that hold it.
type RoleView struct {
	Name          string          `json:"name"`
	Rules         []Rule          `json:"rules"`
	ClusterAccess []ClusterAccess `json:"cluster_access"`
	Subjects      []string        `json:"subjects"`
}

// View describes the loaded policy. A nil engine (RBAC off) is version
// "none" with no roles.
func (e *Engine) View() View {
	if e == nil {
		return View{Version: NoPolicyVersion, Roles: []RoleView{}}
	}
	p := e.current.Load()
	v := View{Version: p.version, Default: p.Default, Roles: []RoleView{}}
	if !p.loadedAt.IsZero() {
		v.LoadedAt = &p.loadedAt
	}
	for _, r := range p.Roles {
		v.Roles = append(v.Roles, p.roleView(r))
	}
	return v
}

func (p *Policy) roleView(r Role) RoleView {
	v := RoleView{Name: r.Name, Rules: []Rule{}, ClusterAccess: []ClusterAccess{}, Subjects: []string{}}
	for _, rule := range r.Rules {
		v.Rules = append(v.Rules, Rule{orEmpty(rule.Clusters), orEmpty(rule.Namespaces), orEmpty(rule.Resources), orEmpty(rule.Verbs)})
	}
	for _, ca := range r.ClusterAccess {
		ca.Clusters, ca.Namespaces = orEmpty(ca.Clusters), orEmpty(ca.Namespaces)
		v.ClusterAccess = append(v.ClusterAccess, ca)
	}
	for _, b := range p.Bindings {
		if anyEqual(b.Roles, r.Name) {
			v.Subjects = append(v.Subjects, b.Subject)
		}
	}
	return v
}

// orEmpty keeps a missing list as [] rather than null in JSON.
func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
