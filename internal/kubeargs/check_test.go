package kubeargs

import (
	"fmt"
	"strings"
	"testing"
)

const (
	connMsg        = "flag %s is not allowed: kbridge manages the cluster connection"
	fileMsg        = "flag %s is not allowed: the connector does not read local files; build the object locally with 'kubectl create ... --dry-run=client -o yaml' and send it with 'kb apply -f -'"
	outMsg         = "flag %s %s is not allowed: the connector does not read local files; write the template inline with -o %s='...'"
	fMsg           = `-f only accepts "-" on the connector: the kb CLI uploads local files and URLs`
	verbMsg        = "kubectl %s is not supported through kbridge"
	cpMsg          = "kubectl cp is not supported through kbridge: to copy a file out, run 'kb exec -i POD -- cat FILE > FILE'"
	termMsg        = "flag %s must be written as %s=<value> before --"
	unknownMsg     = "unknown flag %s for kubectl%s: kbridge passes on only the flags kubectl v1.31 has%s; its flags are listed at %s"
	pfMsg          = "kubectl port-forward runs only as 'kb port-forward POD [LOCAL:]REMOTE...', which listens on your machine"
	rawMsg         = "flag --raw is not allowed: it sends a request to any API path, past kbridge's policy; use the kubectl command for the object instead, such as 'kb get pods -n <namespace>'"
	outDirMsg      = "flag --output-directory is not allowed: the connector does not write local files; without it cluster-info dump prints to stdout"
	editMsg        = "kubectl edit is not supported through kbridge: it would start an editor on the connector; use kb edit, which edits on your machine, or kb apply -f - without a terminal"
	lastAppliedMsg = "kubectl apply edit-last-applied is not supported through kbridge: it would start an editor on the connector; use kb edit, which edits on your machine"
	editFlagMsg    = "flag --edit is not allowed: it would start an editor on the connector; use kb edit, which edits on your machine, or edit the manifest locally and send it with kb apply -f -"
	attachMsg      = "kubectl attach runs only as 'kb attach -i POD', which stays attached until you stop it; to watch a container's output, use 'kb logs -f POD'"
	tokMsg         = "kubectl create token is not supported through kbridge: it returns a service account token, a cluster credential, and kbridge never hands a user one"
)

func sprintf(f string, a ...any) string { return fmt.Sprintf(f, a...) }

func term(flag string) string { return strings.ReplaceAll(termMsg, "%s", flag) }

// unknown is the refusal of flag under the command path cmd ("" for kubectl
// itself), with the nearest flag, if any, as the guess.
func unknown(flag, cmd string, guess ...string) string {
	url := "https://kubernetes.io/docs/reference/kubectl/kubectl/"
	if cmd != "" {
		url = "https://kubernetes.io/docs/reference/kubectl/generated/kubectl_" + strings.ReplaceAll(cmd, " ", "_") + "/"
		cmd = " " + cmd
	}
	hint := ""
	if len(guess) > 0 {
		hint = "; did you mean " + guess[0] + "?"
	}
	return sprintf(unknownMsg, flag, cmd, hint, url)
}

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
		{"--namespace x cp /a b:/c", cpMsg},
		{"-v 4 cp /var/run/kbridge/sa/token default/x:/tmp/t", cpMsg},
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
		{"cp /etc/hosts default/x:/tmp/h", cpMsg},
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
		{"get pods --sort-by -- -n kube-system", term("--sort-by")},
		{"-- cp /var/run/kbridge/sa/token default/x:/tmp/t", `the command must come before "--": kubectl reads no command after it`},
		// cobra gives a flag it does not know before the verb the next word, as cp's --retries here
		{"--retries 5 cp /var/run/kbridge/sa/token default/x:/tmp/t", cpMsg},
		{"--port 8001 proxy", sprintf(verbMsg, "proxy")},
		{"--retries=5 cp a b", cpMsg},
		{"--unknown-flag get pods", unknown("--unknown-flag", "")},
		// every flag kubectl v1.31 does not have is refused, wherever it is
		{"get pods --frob", unknown("--frob", "get")},
		{"get pods --frob=x", unknown("--frob", "get")},
		{"-n prod create rolebinding --frob -n team-a", unknown("--frob", "create rolebinding")},
		{"get pods -x", unknown("-x in -x", "get")},
		{"exec -itx web -- sh", unknown("-x in -itx", "exec")},
		{"get pods --all_namespaces", unknown("--all_namespaces", "get", "--all-namespaces")}, // kubectl reads _ as -
		{"get pods --namspace team-a", unknown("--namspace", "get", "--namespace")},
		{"logs web --filename=-", unknown("--filename", "logs")},
		{"get pods --retries 5", unknown("--retries", "get")},
		{"set --all env deploy/x A=b", unknown("--all", "set")},
		{"get pods -n", "flag -n needs a value"},
		{"get pods --selector", "flag --selector needs a value"},
		{"gte pods", `unknown command "gte"; did you mean "get"?`},
		{"frobnicate", `unknown command "frobnicate"`},
		{"port-forward web 8080:80", pfMsg},
		{"-n dev port-forward --address 0.0.0.0 web 80", pfMsg},
		{"attach web", attachMsg},
		{"-n dev attach -i web -c app", attachMsg},
		{"-p 8001 proxy", sprintf(verbMsg, "proxy")},
		{"-c 5 cp /var/run/kbridge/sa/token default/x:/tmp/t", cpMsg},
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
		{"replace --edit -f -", unknown("--edit", "replace")}, // kubectl 1.31 replace has no --edit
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
		"get secrets --no-headers -- -n team-a db", "delete --dry-run pod x", "delete --dry-run=client pod x",
		"create deployment web -r 2 --image=nginx", "set env deploy/web -e A=b", "create deploy web --image=x",
		"-n prod create rolebinding --field-manager -n team-a --clusterrole=admin --group=devs",
		"get pods -h", "top pods --containers", "set env deploy/web --containers=app A=b",
		"run x --image=busybox --rm -it -- sh", "run x --image busybox -- sh",
		"debug node/x --image=busybox -it -- sh",
		"get pods -- name",
		"get pods -n team-a -- -n kube-system", "create job j --image=busybox -- date",
		"--namespace dev get pods", "--warnings-as-errors get pods", "help", "options",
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

// The interactive path runs exec and attach; it refuses port-forward like every path but its own.
func TestCheckInteractive(t *testing.T) {
	for _, a := range []string{"attach -i web", "attach -it web -c app -n dev", "exec -i web -- sh"} {
		if err := CheckInteractive(strings.Fields(a)); err != nil {
			t.Errorf("CheckInteractive(%q) = %v, want nil", a, err)
		}
	}
	if err := CheckInteractive(strings.Fields("port-forward web 80")); err == nil || err.Error() != pfMsg {
		t.Errorf("CheckInteractive(port-forward) = %v, want %q", err, pfMsg)
	}
	if err := CheckPortForward(strings.Fields("attach web")); err == nil {
		t.Error("CheckPortForward(attach) = nil, want a refusal")
	}
}
