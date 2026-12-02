package cli

import (
	"reflect"
	"strings"
	"testing"
)

func TestParsePortForwardArgs(t *testing.T) {
	local := []string{"127.0.0.1"}
	cases := []struct {
		name string
		in   string
		want pfTarget
		ok   bool
		err  string
	}{
		{"local:remote", "port-forward p 8080:80",
			pfTarget{pod: "p", addresses: local, mappings: []portMapping{{8080, 80}}}, true, ""},
		{"bare remote means same local", "port-forward p 6379",
			pfTarget{pod: "p", addresses: local, mappings: []portMapping{{6379, 6379}}}, true, ""},
		{"random local", "port-forward p :5432",
			pfTarget{pod: "p", addresses: local, mappings: []portMapping{{0, 5432}}}, true, ""},
		{"multi + namespace", "port-forward -n prod p 8080:80 6379:6379",
			pfTarget{namespace: "prod", pod: "p", addresses: local, mappings: []portMapping{{8080, 80}, {6379, 6379}}}, true, ""},
		{"-n before the verb", "-n team port-forward web 80",
			pfTarget{namespace: "team", pod: "web", addresses: local, mappings: []portMapping{{80, 80}}}, true, ""},
		{"-n=", "port-forward -n=team web 80",
			pfTarget{namespace: "team", pod: "web", addresses: local, mappings: []portMapping{{80, 80}}}, true, ""},
		{"-nteam", "port-forward -nteam web 80",
			pfTarget{namespace: "team", pod: "web", addresses: local, mappings: []portMapping{{80, 80}}}, true, ""},
		// kb listens on this machine, so it binds --address itself
		{"--address", "port-forward --address 0.0.0.0 svc/web 9999:80",
			pfTarget{pod: "svc/web", addresses: []string{"0.0.0.0"}, mappings: []portMapping{{9999, 80}}}, true, ""},
		{"--address list", "port-forward --address=localhost,10.0.0.5 web 80",
			pfTarget{pod: "web", addresses: []string{"127.0.0.1", "10.0.0.5"}, mappings: []portMapping{{80, 80}}}, true, ""},
		{"--address not an IP", "port-forward --address example.com web 80", pfTarget{}, true,
			`--address example.com: give IP addresses or localhost, separated by commas`},
		{"unhandled flag", "port-forward web 80 --pod-running-timeout=1m", pfTarget{}, true,
			"flag --pod-running-timeout is not supported by kb port-forward"},
		{"global flag", "-v 6 port-forward web 80", pfTarget{}, true, "flag --v is not supported by kb port-forward"},
		{"not port-forward", "get pods", pfTarget{}, false, ""},
		{"missing pod", "port-forward", pfTarget{}, true, "kb port-forward needs a pod and a port"},
		{"missing ports", "port-forward p", pfTarget{}, true, "kb port-forward needs a pod and a port"},
		{"bad port", "port-forward p 80:x", pfTarget{}, true, `invalid port "80:x"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := parsePortForwardArgs(strings.Fields(tc.in))
			if ok != tc.ok || (err == nil) != (tc.err == "") || (err != nil && !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("ok=%v err=%v, want ok=%v err containing %q", ok, err, tc.ok, tc.err)
			}
			if err == nil && ok && !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
		})
	}
}

// A port-forward kb cannot run is refused here: it must never fall through to the
// one-shot path, where kubectl would listen on the connector pod.
func TestPortForward_NeverFallsThrough(t *testing.T) {
	for _, args := range []string{"port-forward web 80 --pod-running-timeout=1m", "port-forward web"} {
		r := runKB(t, okReply, strings.Fields(args)...)
		if r.code != 10 || len(r.sent) != 0 {
			t.Errorf("%s: exit %d sent %v, want 10 and nothing sent", args, r.code, r.sent)
		}
	}
}

func TestPortForwardSessionError(t *testing.T) {
	err := pfSessionFailed("port-forward ended: ", "connector disconnected")
	if want := (&failure{kindClusterUnavailable, "connector disconnected"}); !reflect.DeepEqual(err, want) {
		t.Errorf("got %#v, want %#v", err, want)
	}
}
