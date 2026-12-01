package cli

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseExecArgs(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want execTarget
		ok   bool
	}{
		{"interactive shell", []string{"exec", "-it", "mypod", "--", "sh"},
			execTarget{pod: "mypod", command: []string{"sh"}, tty: true, stdin: true}, true},
		{"with container and namespace", []string{"exec", "-i", "-t", "-n", "prod", "p", "-c", "app", "--", "bash", "-l"},
			execTarget{namespace: "prod", pod: "p", container: "app", command: []string{"bash", "-l"}, tty: true, stdin: true}, true},
		{"stdin only", []string{"exec", "-i", "p", "--", "sh"},
			execTarget{pod: "p", command: []string{"sh"}, stdin: true}, true},
		{"non-interactive exec is not handled here", []string{"exec", "p", "--", "ls"},
			execTarget{}, false},
		{"not an exec command", []string{"get", "pods"}, execTarget{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseExecArgs(tc.in)
			if ok != tc.ok {
				t.Fatalf("ok=%v want %v", ok, tc.ok)
			}
			if ok && !reflect.DeepEqual(got, tc.want) {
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
