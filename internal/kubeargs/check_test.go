package kubeargs

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const (
	connMsg        = "flag %s is not allowed: kbridge manages the cluster connection"
	fileMsg        = "flag %s is not allowed: the connector does not read local files; build the object locally with 'kubectl create ... --dry-run=client -o yaml' and send it with 'kb apply -f -'"
	outMsg         = "flag %s %s is not allowed: the connector does not read local files; write the template inline with -o %s='...'"
	fMsg           = `-f only accepts "-" on the connector: the kb CLI uploads local files and URLs`
	verbMsg        = "kubectl %s is not supported through kbridge"
	termMsg        = "flag %s must be written as %s=<value> before --"
	leadMsg        = "flag %s must come after the command or be written as %s=<value>"
	rawMsg         = "flag --raw is not allowed: it sends a request to any API path, past kbridge's policy; use the kubectl command for the object instead, such as 'kb get pods -n <namespace>'"
	outDirMsg      = "flag --output-directory is not allowed: the connector does not write local files; without it cluster-info dump prints to stdout"
	editMsg        = "kubectl edit is not supported through kbridge: it would start an editor on the connector; use kb edit, which edits on your machine, or kb apply -f - without a terminal"
	lastAppliedMsg = "kubectl apply edit-last-applied is not supported through kbridge: it would start an editor on the connector; use kb edit, which edits on your machine"
	editFlagMsg    = "flag --edit is not allowed: it would start an editor on the connector; use kb edit, which edits on your machine, or edit the manifest locally and send it with kb apply -f -"
	tokMsg         = "kubectl create token is not supported through kbridge: it returns a service account token, a cluster credential, and kbridge never hands a user one"
)

func sprintf(f string, a ...any) string { return fmt.Sprintf(f, a...) }

func term(flag string) string { return strings.ReplaceAll(termMsg, "%s", flag) }

func lead(flag string) string { return strings.ReplaceAll(leadMsg, "%s", flag) }

func TestCheck(t *testing.T) {
	refused := []struct {
		args string
		want string
	}{
		{"get pods --server=https://evil", sprintf(connMsg, "--server")},
		{"get pods -shttps://evil", sprintf(connMsg, "-s")},
		{"get pods --token x", sprintf(connMsg, "--token")},
		{"get pods --kubeconfig /k", sprintf(connMsg, "--kubeconfig")},
		{"get pods --as=admin", sprintf(connMsg, "--as")},
		{"--namespace x cp /a b:/c", sprintf(verbMsg, "cp")},
		{"-v 4 cp /var/run/kbridge/sa/token default/x:/tmp/t", sprintf(verbMsg, "cp")},
		{"--request-timeout 5s config view", sprintf(verbMsg, "config")},
		{"apply -f /etc/passwd", fMsg},
		{"apply -f https://x/y.yaml", fMsg},
		{"apply -Rf /dir", fMsg},
		{"apply --filename=/dir", fMsg},
		{"apply -k ./d", sprintf(fileMsg, "-k")},
		{"create configmap x --from-file=/var/run/kbridge/sa/token", sprintf(fileMsg, "--from-file")},
		{"create secret tls x --cert=/a --key=/b", sprintf(fileMsg, "--cert")},
		{"get pods -o go-template-file=/t", sprintf(outMsg, "-o", "go-template-file", "go-template")},
		{"get pods -o=go-template-file=/t", sprintf(outMsg, "-o", "go-template-file", "go-template")},
		{"get pods -ojsonpath-file=/t", sprintf(outMsg, "-o", "jsonpath-file", "jsonpath")},
		{"get pods --output=custom-columns-file=/t", sprintf(outMsg, "--output", "custom-columns-file", "custom-columns")},
		{"patch deploy x --patch-file /p", sprintf(fileMsg, "--patch-file")},
		{"cp /etc/hosts default/x:/tmp/h", sprintf(verbMsg, "cp")},
		{"proxy", sprintf(verbMsg, "proxy")},
		{"config view", sprintf(verbMsg, "config")},
		{"kustomize ./d", sprintf(verbMsg, "kustomize")},
		// a value flag swallows "--", so the flags after it are live to kubectl
		{"create configmap x --dry-run=client -o yaml --field-manager -- --from-file=/var/run/kbridge/sa/token",
			term("--field-manager")},
		{"apply --field-manager -- -f /var/run/kbridge/sa/token", term("--field-manager")},
		{"patch cm x --subresource -- --patch-file=/var/run/kbridge/sa/token", term("--subresource")},
		{"debug node/x --profile -- --custom=/var/run/kbridge/sa/token", sprintf(fileMsg, "--profile")},
		{"debug node/x --image -- --custom=/var/run/kbridge/sa/token", term("--image")},
		{"run x --image=busybox --overrides -- sh", term("--overrides")},
		{"exec web -c -- --kubeconfig=/k sh", term("-c")},
		{"exec web -itn -- --server=x sh", term("-n")},
		{"exec web -v -- --token=x sh", term("-v")},
		// kbridge cannot tell a non-container verb's boolean flags, so a flag before "--" may take it
		{"get secrets --no-headers -- -n team-a db", term("--no-headers")},
		{"get pods --sort-by -- -n kube-system", term("--sort-by")},
		{"-- cp /var/run/kbridge/sa/token default/x:/tmp/t", sprintf(verbMsg, "cp")},
		// cobra lets an unknown flag before the verb take the next token, so the verb would hide behind it
		{"--retries 5 cp /var/run/kbridge/sa/token default/x:/tmp/t", lead("--retries")},
		{"--port 8001 proxy", lead("--port")},
		{"--retries=5 cp a b", sprintf(verbMsg, "cp")},
		{"--unknown-flag get pods", lead("--unknown-flag")},
		{"-p 8001 proxy", sprintf(verbMsg, "proxy")},
		{"-c 5 cp /var/run/kbridge/sa/token default/x:/tmp/t", sprintf(verbMsg, "cp")},
		{"get --raw /api/v1/namespaces/prod/secrets", rawMsg},
		{"get --raw=/api/v1/namespaces/prod/secrets", rawMsg},
		{"create --raw /api/v1/namespaces/prod/serviceaccounts/default/token -f -", rawMsg},
		{"delete --raw /api/v1/namespaces/prod/pods/x", rawMsg},
		{"create token default", tokMsg},
		{"create -n dev token default", tokMsg},
		{"create --field-manager x token default", tokMsg},
		{"create --dry-run=client token default", tokMsg},
		{"edit deploy/web", editMsg},
		{"-n dev edit cm/x", editMsg},
		{"apply edit-last-applied deploy/x", lastAppliedMsg},
		{"apply -n x edit-last-applied deploy/x", lastAppliedMsg},
		{"create --edit -f -", editFlagMsg},
		{"create -f - --edit", editFlagMsg},
		{"create --edit=true -f -", editFlagMsg},
		{"replace --edit -f -", editFlagMsg},
		{"cluster-info dump --output-directory=/tmp/x", outDirMsg},
		{"cluster-info dump --output-directory /tmp/x", outDirMsg},
		{"cluster-info --output-directory /tmp/x dump", outDirMsg},
	}
	for _, tc := range refused {
		err := Check(strings.Fields(tc.args))
		if err == nil || err.Error() != tc.want {
			t.Errorf("Check(%q) = %v, want %q", tc.args, err, tc.want)
		}
	}
	allowed := []string{
		"get pods -n dev", "apply -f -", "logs -f web -n dev", "logs -fp web",
		"exec -itn dev web -- cat /etc/passwd",
		"exec -n dev web -- curl --server x -f /x",
		"get pods -o wide", "get pods -o jsonpath={.items[0]}",
		"get pods -l app=x -nfoo", "-n dev get pods",
		"-v 4 get pods", "--request-timeout=5s get pods",
		"exec web -c app -- sh", "exec --stdin --tty web -- sh", "exec web --stdin -- sh",
		"run x --image=busybox --rm -it -- sh", "run x --image busybox -- sh",
		"debug node/x --image=busybox -it -- sh",
		"get pods -- name",
		"get pods -n team-a -- -n kube-system", "create job j --image=busybox -- date",
		"--namespace dev get pods", "--warnings-as-errors get pods", "get pods --retries 5",
		"cluster-info", "cluster-info dump", "-n dev cluster-info dump", // the policy checks dump in every namespace
		"create secret generic token --from-literal=a=b", "create sa token",
		"get secret token", "create configmap dump",
		"create --edit=false -f -", "apply view-last-applied deploy/x", "get cm edit-last-applied",
	}
	allowed = append(allowed, "", "-n dev") // no verb at all
	for _, a := range allowed {
		if err := Check(strings.Fields(a)); err != nil {
			t.Errorf("Check(%q) = %v, want nil", a, err)
		}
	}
}

func TestCheck_KnowsPinnedKubectlFlags(t *testing.T) {
	bin := os.Getenv("KBRIDGE_KUBECTL")
	if bin == "" {
		t.Skip("KBRIDGE_KUBECTL not set")
	}
	known := slices.Concat(connectionFlags, fileFlags, []string{"-f", "--filename"}, benignFlags)
	re := regexp.MustCompile(`--[a-z0-9-]+`)
	assertBoolFlagsBoolean(t, bin)
	assertCommonFlagArity(t, bin)
	for _, sub := range [][]string{{"options"}, {"apply", "--help"}} {
		out, err := exec.Command(bin, sub...).CombinedOutput()
		if err != nil {
			t.Fatalf("kubectl %v: %v", sub, err)
		}
		if sub[0] == "options" {
			assertValueOptionsSkipped(t, string(out))
		}
		for _, f := range re.FindAllString(string(out), -1) {
			if mentionsRisk(f) && !slices.Contains(known, f) {
				t.Errorf("kubectl %v: flag %s is not in the check tables", sub, f)
			}
		}
	}
}

// benignFlags match the risk words but neither read files nor change the connection.
var benignFlags = []string{"--server-side", "--match-server-version", "--allow-missing-template-keys"}

func mentionsRisk(flag string) bool {
	for _, w := range []string{"file", "kustomize", "cert", "key", "server", "token", "kubeconfig"} {
		if strings.Contains(flag, w) {
			return true
		}
	}
	return false
}

var optionLine = regexp.MustCompile(`(?m)^\s+(?:(-\w), )?(--[\w-]+)=(.*?):`)

// assertValueOptionsSkipped fails when a global option is not classified as kubectl classifies it,
// or when verbOf does not skip a value-taking option's value.
func assertValueOptionsSkipped(t *testing.T, options string) {
	t.Helper()
	for _, m := range optionLine.FindAllStringSubmatch(options, -1) {
		if m[3] == "true" || m[3] == "false" {
			if !slices.Contains(globalBoolFlags, m[2]) {
				t.Errorf("global boolean option %s is not in globalBoolFlags", m[2])
			}
			continue
		}
		if !slices.Contains(globalValueFlags, m[2]) {
			t.Errorf("global value option %s is not in globalValueFlags", m[2])
		}
		for _, name := range []string{m[1], m[2]} {
			if verb, _, _ := verbOf([]string{name, "VALUE", "get"}); name != "" && verb != "get" {
				t.Errorf("verbOf does not skip the value of %s", name)
			}
		}
	}
}

// assertBoolFlagsBoolean fails when a flag the check treats as boolean takes a value at the pinned kubectl.
func assertBoolFlagsBoolean(t *testing.T, bin string) {
	t.Helper()
	for verb, flags := range boolFlags {
		out, err := exec.Command(bin, verb, "--help").CombinedOutput()
		if err != nil {
			t.Fatalf("kubectl %s --help: %v", verb, err)
		}
		var bools []string
		for _, m := range optionLine.FindAllStringSubmatch(string(out), -1) {
			if m[3] == "true" || m[3] == "false" {
				bools = append(bools, m[1], m[2])
			}
		}
		for _, f := range flags {
			if !slices.Contains(bools, f) {
				t.Errorf("kubectl %s: flag %s is not boolean", verb, f)
			}
		}
	}
}

// arityVerbs are the commands whose help assertCommonFlagArity reads.
var arityVerbs = [][]string{{"get"}, {"describe"}, {"delete"}, {"wait"}, {"scale"}, {"patch"}, {"label"},
	{"annotate"}, {"apply"}, {"edit"}, {"expose"}, {"autoscale"}, {"run"}, {"debug"}, {"drain"}, {"logs"},
	{"rollout", "status"}, {"rollout", "undo"}, {"rollout", "history"}, {"rollout", "restart"},
	{"set", "env"}, {"set", "image"}, {"top", "pod"}, {"top", "node"}, {"create", "deployment"}, {"create", "job"}}

// assertCommonFlagArity fails when a flag in commonBoolFlags takes a value, or one in longValueFlags
// is boolean, on any verb that has it at the pinned kubectl.
func assertCommonFlagArity(t *testing.T, bin string) {
	t.Helper()
	for _, verb := range arityVerbs {
		out, err := exec.Command(bin, append(verb, "--help")...).CombinedOutput()
		if err != nil {
			t.Fatalf("kubectl %v --help: %v", verb, err)
		}
		for _, m := range optionLine.FindAllStringSubmatch(string(out), -1) {
			isBool := m[3] == "true" || m[3] == "false"
			if slices.Contains(commonBoolFlags, m[2]) && !isBool || slices.Contains(longValueFlags, m[2]) && isBool {
				t.Errorf("kubectl %v: flag %s is classified wrongly (help: %s)", verb, m[2], m[3])
			}
		}
	}
}

func TestIsBoolFlag(t *testing.T) {
	for flag, want := range map[string]bool{"--warnings-as-errors": true, "--no-headers": true, "--all": true, "--watch": true, "--expose": true, "--resolve": true, "--force": true, "--containers": false, "--output-watch-events": false, "--server": false} {
		if got := IsBoolFlag(flag); got != want {
			t.Errorf("IsBoolFlag(%q) = %v, want %v", flag, got, want)
		}
	}
}

func TestTakesValue(t *testing.T) {
	tests := []struct {
		flag string
		want bool
	}{
		{"--request-timeout", true}, // global value flag
		{"--server", true},          // connection flag
		{"--kustomize", true},       // file flag
		{"--selector", true},        // long form of a short value letter
		{"--output", true},
		{"--output=json", false},
		{"--image", true},
		{"--timeout", true},
		{"--sort-by", true},
		{"--field-selector", true},
		{"--for", true},
		{"--replicas", true},
		{"--to-revision", true},
		{"--revision", true},
		{"--chunk-size", true},
		{"--type", true},
		{"--patch", true},
		{"--subresource", true},
		{"--grace-period", true},
		{"--current-replicas", true},
		{"--all", false},
		{"--watch", false},
		{"--insecure-skip-tls-verify", false}, // global bool
		{"-n", true},
		{"-o", true},
		{"-l", true},
		{"-c", true},
		{"-L", true},
		{"-v", true},
		{"-f", true},
		{"-s", true},
		{"-itn", true},      // cluster ending in a value letter
		{"-nteam-b", false}, // value attached
		{"-ldevn", false},   // n is part of -l's value
		{"-o=json", false},
		{"-it", false},
		{"-w", false},
		{"pods", false},
	}
	for _, tt := range tests {
		t.Run(tt.flag, func(t *testing.T) {
			if got := TakesValue(tt.flag); got != tt.want {
				t.Errorf("TakesValue(%q) = %v, want %v", tt.flag, got, tt.want)
			}
		})
	}
}

func TestEndsFlags(t *testing.T) {
	tests := []struct {
		before, verb string
		want         bool
	}{
		{"", "get", true},
		{"pods", "get", true},
		{"pod -n kube-system", "exec", true},
		{"pod -it", "exec", true},
		{"pod -c", "exec", false},
		{"pods -n", "get", false},
		{"pods --sort-by", "get", false},
		{"pods --no-headers", "get", false}, // boolean, but kbridge does not know get's flags
		{"pods --sort-by=x", "get", true},
	}
	for _, tt := range tests {
		if got := EndsFlags(strings.Fields(tt.before), tt.verb); got != tt.want {
			t.Errorf("EndsFlags(%q, %q) = %v, want %v", tt.before, tt.verb, got, tt.want)
		}
	}
}

func TestIsContainerVerb(t *testing.T) {
	for verb, want := range map[string]bool{"exec": true, "attach": true, "run": true, "debug": true, "get": false, "delete": false, "create": false} {
		if got := IsContainerVerb(verb); got != want {
			t.Errorf("IsContainerVerb(%q) = %v, want %v", verb, got, want)
		}
	}
}

func TestStdinManifest(t *testing.T) {
	tests := []struct {
		args string
		want StdinUse
	}{
		{"apply -f -", StdinRead},
		{"apply -f=-", StdinRead},
		{"apply -f-", StdinRead},
		{"apply --filename -", StdinRead},
		{"apply --filename=-", StdinRead},
		{"apply -Rf -", StdinRead},
		{"-f - apply", StdinRead},
		{"get -n dev -f -", StdinRead},
		{"get pods", StdinUnread},
		{"apply -f file.yaml", StdinUnread},
		{"get pods -- -f -", StdinUnread},
		{"exec web -i -- kubectl apply -f -", StdinUnread},
		{"get -l -f -", StdinUnread},
		{"get -nf -", StdinUnread},
		{"logs -f -", StdinUnread},
		{"get --frob -f -", StdinMaybeRead},
		{"get --frob -f - -f -", StdinRead},
		{"patch x -p -f -", StdinMaybeRead},
		{"get --no-headers -f -", StdinRead},
	}
	for _, tt := range tests {
		if got := StdinManifest(strings.Fields(tt.args)); got != tt.want {
			t.Errorf("StdinManifest(%q) = %v, want %v", tt.args, got, tt.want)
		}
	}
}

func TestMaySubcommand(t *testing.T) {
	tests := []struct {
		rest string
		want bool
	}{
		{"dump", true},
		{"-n dev dump", true},
		{"--request-timeout 5s dump", true},
		{"--namespaces=prod dump", true},
		{"--frob x dump", true}, // x may be --frob's value
		{"--all dump", true},    // --all takes no value
		{"x dump", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := MaySubcommand(strings.Fields(tt.rest), "dump"); got != tt.want {
			t.Errorf("MaySubcommand(%q) = %v, want %v", tt.rest, got, tt.want)
		}
	}
}
