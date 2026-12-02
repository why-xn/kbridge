package cli

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseExecArgs(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want execTarget
		ok   bool
		err  string
	}{
		{"interactive shell", "exec -it mypod -- sh",
			execTarget{pod: "mypod", command: []string{"sh"}, tty: true, stdin: true}, true, ""},
		{"with container and namespace", "exec -i -t -n prod p -c app -- bash -l",
			execTarget{namespace: "prod", pod: "p", container: "app", command: []string{"bash", "-l"}, tty: true, stdin: true}, true, ""},
		{"stdin only", "exec -i p -- sh",
			execTarget{pod: "p", command: []string{"sh"}, stdin: true}, true, ""},
		{"-n before the verb keeps the terminal", "-n team exec -it web -- sh",
			execTarget{namespace: "team", pod: "web", command: []string{"sh"}, tty: true, stdin: true}, true, ""},
		{"-nteam", "exec -it web -nteam -- sh",
			execTarget{namespace: "team", pod: "web", command: []string{"sh"}, tty: true, stdin: true}, true, ""},
		{"-n=team", "exec -i -n=team web -- sh",
			execTarget{namespace: "team", pod: "web", command: []string{"sh"}, stdin: true}, true, ""},
		{"--container= before the pod", "exec -it --container=c web -- sh",
			execTarget{pod: "web", container: "c", command: []string{"sh"}, tty: true, stdin: true}, true, ""},
		{"-cX and a cluster ending in n", "exec -capp -itn team web -- sh",
			execTarget{namespace: "team", pod: "web", container: "app", command: []string{"sh"}, tty: true, stdin: true}, true, ""},
		{"--tty=false", "exec -i --tty=false web -- sh",
			execTarget{pod: "web", command: []string{"sh"}, stdin: true}, true, ""},
		{"unhandled flag", "exec -itq web -- sh", execTarget{}, true,
			"flag --quiet is not supported by an interactive kb exec"},
		{"no pod", "exec -it -- sh", execTarget{}, true, "kb exec needs one pod, and the command after --"},
		{"command without --", "exec -it web sh", execTarget{}, true, "kb exec needs one pod, and the command after --"},
		{"no command at all", "exec -i web", execTarget{}, true, "kb exec needs one pod, and the command after --"},
		{"nothing after --", "exec -it web --", execTarget{}, true, "kb exec needs one pod, and the command after --"},
		{"attach", "attach -i web", execTarget{pod: "web", stdin: true, attach: true}, true, ""},
		{"attach with a terminal and container", "attach -it -n team web -c app",
			execTarget{namespace: "team", pod: "web", container: "app", tty: true, stdin: true, attach: true}, true, ""},
		{"attach takes no command", "attach -i web -- sh", execTarget{}, true, "kb attach needs one pod and no command"},
		{"attach unhandled flag", "attach -iq web", execTarget{}, true,
			"flag --quiet is not supported by kb attach: kb attach [-n NAMESPACE] [-c CONTAINER] -i|-t POD"},
		{"attach without -i is not handled here", "attach web", execTarget{}, false, ""},
		{"non-interactive exec is not handled here", "exec p -- ls", execTarget{}, false, ""},
		{"not an exec command", "get pods", execTarget{}, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := parseExecArgs(strings.Fields(tc.in))
			if ok != tc.ok || (err == nil) != (tc.err == "") || (err != nil && !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("ok=%v err=%v, want ok=%v err containing %q", ok, err, tc.ok, tc.err)
			}
			if err == nil && ok && !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
		})
	}
}

func TestExecDropsTTY(t *testing.T) {
	old := stdinIsTerminal
	defer func() { stdinIsTerminal = old }()
	cases := []struct {
		name     string
		terminal bool
		in       execTarget
		want     execTarget
		warn     string
	}{
		{"no terminal drops -t keeps -i", false, execTarget{pod: "p", command: []string{"sh", "-t"}, tty: true, stdin: true},
			execTarget{pod: "p", command: []string{"sh", "-t"}, stdin: true}, "warning: no terminal on stdin, running without -t\n"},
		{"terminal keeps -t", true, execTarget{tty: true, stdin: true}, execTarget{tty: true, stdin: true}, ""},
		{"no -t, nothing to say", false, execTarget{stdin: true}, execTarget{stdin: true}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdinIsTerminal = func() bool { return tc.terminal }
			var w strings.Builder
			if got := withoutTTY(tc.in, &w); !reflect.DeepEqual(got, tc.want) || w.String() != tc.warn {
				t.Fatalf("got %+v %q, want %+v %q", got, w.String(), tc.want, tc.warn)
			}
		})
	}
}

// A session cut short reports why as kbridge's own failure, like a cut stream;
// a command that ran keeps its own exit code.
func TestSessionEnd(t *testing.T) {
	cases := []struct {
		name string
		code int32
		msg  string
		want error
	}{
		{"clean exit", 0, "", nil},
		{"command failed", 2, "", exitCode(2)},
		{"connector went away", -1, "connector disconnected", &failure{kindClusterUnavailable, "connector disconnected"}},
		{"cut for another reason", -1, "canceled", &failure{kindUnavailable, "canceled"}},
		{"cut with no reason", -1, "", &failure{kindUnavailable, "the session ended before the command finished; run it again"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := sessionEnd(c.code, c.msg); !reflect.DeepEqual(got, c.want) {
				t.Errorf("sessionEnd(%d, %q) = %#v, want %#v", c.code, c.msg, got, c.want)
			}
		})
	}
}

// A one-shot's output that is not UTF-8 is printed byte for byte.
func TestExecResponsePrintsBytes(t *testing.T) {
	raw := string([]byte{0x00, 0xff, 'a', 0x9b})
	for _, r := range []ExecResponse{{Output: "�", OutputBytes: []byte(raw)}, {Output: "text"}} {
		want := r.Output
		if r.OutputBytes != nil {
			want = raw
		}
		if got := captureStdout(t, func() { r.print() }); got != want {
			t.Errorf("printed %q, want %q", got, want)
		}
	}
}

// kb port-forward --help shows kb's own form, not kubectl's.
func TestKubectlHelpShowsKbForms(t *testing.T) {
	defer kubectlCmd.SetOut(nil)
	for args, want := range map[string]string{
		"port-forward --help": "--address", "attach -h": attachUsage, "get pods -h": "kubectl_get/",
	} {
		var out strings.Builder
		kubectlCmd.SetOut(&out)
		if err := kubectlHelp(kubectlCmd, strings.Fields(args)); err != nil || !strings.Contains(out.String(), want) {
			t.Errorf("%s: %v %q, want %q", args, err, out.String(), want)
		}
	}
}
