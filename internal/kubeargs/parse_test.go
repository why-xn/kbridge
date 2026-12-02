package kubeargs

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	tests := []struct {
		args, path, flags, words string
	}{
		// kubectl gives --field-manager the next word whatever it is, so -n is its value
		{"-n prod create rolebinding --field-manager -n team-a --clusterrole=admin",
			"create rolebinding", "--namespace=prod --field-manager=-n --clusterrole=admin", "rolebinding team-a"},
		{"create -o yaml deploy web --image x", "create deployment", "--output=yaml --image=x", "deploy web"},
		{"create --image x deployment web", "create deployment", "--image=x", "deployment web"},
		{"top pods --containers", "top pod", "--containers", "pods"},
		{"set env deploy/web --containers app", "set env", "--containers=app", "env deploy/web"},
		{"delete --dry-run pod x", "delete", "--dry-run", "pod x"},
		{"create deployment web -r 2", "create deployment", "--replicas=2", "deployment web"},
		{"set env deploy/web -e A=b", "set env", "--env=A=b", "env deploy/web"},
		{"exec -itnteam web -- ls -h", "exec", "--stdin --tty --namespace=team", "web"},
		{"exec -i=false -c=app web", "exec", "--stdin=false --container=app", "web"},
		{"logs -fp web", "logs", "--follow --previous", "web"},
		{"patch cm x -p {}", "patch", "--patch={}", "cm x"},
		{"get pods -- -n x", "get", "", "pods"},
		{"-v 6 get pods", "get", "--v=6", "pods"},
		{"auth reconcile -f -", "auth reconcile", "--filename=-", "reconcile"},
		{"rollout statsu deploy/x", "rollout", "", "statsu deploy/x"},
		{"", "", "", ""},
	}
	for _, tt := range tests {
		line, err := Parse(strings.Fields(tt.args))
		if err != nil {
			t.Errorf("Parse(%q) = %v", tt.args, err)
			continue
		}
		var flags []string
		for _, f := range line.Flags {
			if f.HasValue {
				flags = append(flags, f.Name+"="+f.Value)
			} else {
				flags = append(flags, f.Name)
			}
		}
		got := [3]string{strings.Join(line.Path, " "), strings.Join(flags, " "), strings.Join(line.Words, " ")}
		if want := [3]string{tt.path, tt.flags, tt.words}; got != want {
			t.Errorf("Parse(%q) = %q, want %q", tt.args, got, want)
		}
	}
}

func TestStdinManifest(t *testing.T) {
	tests := []struct {
		args string
		want bool
	}{
		{"apply -f -", true},
		{"apply -f=-", true},
		{"apply -f-", true},
		{"apply --filename -", true},
		{"apply --filename=-", true},
		{"apply -Rf -", true},
		{"-f - apply", true},
		{"get -n dev -f -", true},
		{"get --no-headers -f -", true},
		{"get pods", false},
		{"apply -f file.yaml", false},
		{"get pods -- -f -", false},
		{"exec web -i -- kubectl apply -f -", false},
		{"get -l -f -", false},
		{"get -nf -", false},
		{"logs -f -", false},
		{"patch x -p -f -", false},
		{"get --frob -f -", true}, // refused by Check; a caller that checks the manifest fails closed
	}
	for _, tt := range tests {
		if got := StdinManifest(strings.Fields(tt.args)); got != tt.want {
			t.Errorf("StdinManifest(%q) = %v, want %v", tt.args, got, tt.want)
		}
	}
}

func TestClosest(t *testing.T) {
	for word, want := range map[string]string{"gte": "get", "aplly": "apply", "desribe": "describe", "frobnicate": "", "lgos": "logs"} {
		if got := Closest(word, Commands()); got != want {
			t.Errorf("Closest(%q) = %q, want %q", word, got, want)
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

var optionLine = regexp.MustCompile(`(?m)^\s+(?:-(\w), )?--([\w-]+)=(.*?):`)

// TestTables_MatchPinnedKubectl compares the tables with the help of the kubectl at
// KBRIDGE_KUBECTL (the connector image's): every flag it lists is known, with its shorthand,
// and every flag whose default is true or false is boolean.
func TestTables_MatchPinnedKubectl(t *testing.T) {
	bin := os.Getenv("KBRIDGE_KUBECTL")
	if bin == "" {
		t.Skip("KBRIDGE_KUBECTL not set")
	}
	assertHelpMatches(t, bin, []string{"options"}, specs[""])
	for path := range commandFlags {
		assertHelpMatches(t, bin, append(strings.Fields(path), "--help"), specs[path])
	}
}

func assertHelpMatches(t *testing.T, bin string, args []string, spec flagSpec) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = []string{"HOME=" + t.TempDir(), "KUBECONFIG=/nonexistent"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl %v: %v", args, err)
	}
	for _, m := range optionLine.FindAllStringSubmatch(string(out), -1) {
		short, long, def := m[1], m[2], m[3]
		takes, known := spec.long[long]
		switch {
		case !known:
			t.Errorf("kubectl %v: flag --%s is not in the tables", args, long)
		case short != "" && spec.short[short[0]] != long:
			t.Errorf("kubectl %v: -%s is not --%s in the tables", args, short, long)
		case (def == "true" || def == "false") && takes:
			t.Errorf("kubectl %v: boolean flag --%s takes a value in the tables", args, long)
		}
	}
}
