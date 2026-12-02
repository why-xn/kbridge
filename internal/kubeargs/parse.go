package kubeargs

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Flag is one flag of a command line as kubectl reads it.
type Flag struct {
	Name     string // the long name with "--", whichever form was written: -f under apply is --filename
	Value    string // the text after "=", the rest of a short cluster, or the next word
	HasValue bool   // false for a boolean flag written alone
	At       int    // the index of the word the flag is written in
	Off      int    // for a short flag, the index of its letter in that word; 0 for a long one
	Next     bool   // the value is the next word, args[At+1]
}

// Line is a command line read the way kubectl v1.31 reads it: cobra finds the command path,
// then pflag reads every flag with that command's own flags and the global ones.
type Line struct {
	Path    []string // the verb, then its subcommands, aliases resolved
	VerbAt  int      // the index of the verb, len(args) when there is none
	Flags   []Flag
	Words   []string // the positional words other than the verb, before a real "--"
	Dash    []string // the words after a real "--"
	HasDash bool
}

// Verb is the first word of the command path, or "".
func (l Line) Verb() string {
	if len(l.Path) == 0 {
		return ""
	}
	return l.Path[0]
}

// Parse reads args the way kubectl v1.31 does. It refuses what kubectl would refuse or read
// in a way kbridge cannot follow: an unknown command, an unknown flag, a flag without its
// value. The returned Line has its Path even when a flag is refused.
func Parse(args []string) (Line, error) {
	line := Line{VerbAt: len(args)}
	path, at, err := resolve(args)
	line.Path, line.VerbAt = path, at
	if err != nil {
		return line, err
	}
	if len(path) == 0 && hasDash(args) {
		return line, fmt.Errorf(`the command must come before "--": kubectl reads no command after it`)
	}
	set := flagsFor(path)
	for i := 0; i < len(args); i++ {
		tok := args[i]
		switch {
		case tok == "--":
			line.HasDash, line.Dash = true, append([]string{}, args[i+1:]...)
			return line, nil
		case len(tok) > 1 && tok[0] == '-':
			used, err := line.readFlag(set, args, i)
			if err != nil {
				return line, err
			}
			i += used
		case i != at:
			line.Words = append(line.Words, tok)
		}
	}
	return line, nil
}

func hasDash(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return true
		}
	}
	return false
}

// readFlag reads the flag word args[i] into l and returns how many words after it it took.
func (l *Line) readFlag(set flagSpec, args []string, i int) (int, error) {
	if strings.HasPrefix(args[i], "--") {
		return l.readLong(set, args, i)
	}
	return l.readShort(set, args, i)
}

func (l *Line) readLong(set flagSpec, args []string, i int) (int, error) {
	name, val, hasEq := strings.Cut(args[i][2:], "=")
	takes, known := set.long[name]
	if !known {
		return 0, unknownFlag("--"+name, l.Path)
	}
	f := Flag{Name: "--" + name, Value: val, HasValue: hasEq, At: i}
	used := 0
	if !hasEq && takes {
		if i+1 >= len(args) {
			return 0, fmt.Errorf("flag --%s needs a value", name)
		}
		f.Value, f.HasValue, f.Next, used = args[i+1], true, true, 1
	}
	l.Flags = append(l.Flags, f)
	return used, nil
}

// readShort reads a cluster such as -itn as pflag does: letter by letter, until a value
// letter takes the rest of the word, or the next word when it is the last letter.
func (l *Line) readShort(set flagSpec, args []string, i int) (int, error) {
	tok := args[i]
	for j := 1; j < len(tok); j++ {
		name, known := set.short[tok[j]]
		if !known {
			return 0, unknownFlag(fmt.Sprintf("-%c in %s", tok[j], tok), l.Path)
		}
		f := Flag{Name: "--" + name, At: i, Off: j}
		switch {
		case j+2 < len(tok) && tok[j+1] == '=':
			f.Value, f.HasValue = tok[j+2:], true
		case !set.long[name]:
			l.Flags = append(l.Flags, f)
			continue
		case j+1 < len(tok):
			f.Value, f.HasValue = tok[j+1:], true
		case i+1 < len(args):
			f.Value, f.HasValue, f.Next = args[i+1], true, true
			l.Flags = append(l.Flags, f)
			return 1, nil
		default:
			return 0, fmt.Errorf("flag -%c needs a value", tok[j])
		}
		l.Flags = append(l.Flags, f)
		return 0, nil
	}
	return 0, nil
}

// unknownFlag refuses flag, with the nearest flag the command has and where its
// flags are listed: kb's help does not list kubectl's, and the caller may have no kubectl.
func unknownFlag(flag string, path []string) error {
	cmd := strings.Join(append([]string{"kubectl"}, path...), " ")
	msg := fmt.Sprintf("unknown flag %s for %s: kbridge passes on only the flags kubectl v1.31 has", flag, cmd)
	if s := closestFlag(flag, path); s != "" {
		msg += fmt.Sprintf("; did you mean %s?", s)
	}
	return errors.New(msg + "; its flags are listed at " + FlagsURL(path))
}

// closestFlag is the long flag of path nearest to a mistyped --flag, or "": only
// one Check would pass, and only within fewer edits than half the word, so a
// short word is not "corrected" into another flag.
func closestFlag(flag string, path []string) string {
	word, long := strings.CutPrefix(flag, "--")
	if !long {
		return ""
	}
	var names []string
	for name := range flagsFor(path).long {
		f := "--" + name
		if !slices.Contains(connectionFlags, f) && !slices.Contains(fileFlags, f) {
			names = append(names, name)
		}
	}
	slices.Sort(names) // a tie goes the same way every time
	if s := Closest(word, names); s != "" && 2*distance(word, s) < len(word) {
		return "--" + s
	}
	return ""
}

// FlagsURL is the kubectl reference page that lists the flags of path.
func FlagsURL(path []string) string {
	if len(path) == 0 {
		return "https://kubernetes.io/docs/reference/kubectl/kubectl/"
	}
	return "https://kubernetes.io/docs/reference/kubectl/generated/kubectl_" + strings.Join(path, "_") + "/"
}

// resolve finds the command path the way cobra does: at each level the first word that is
// neither a flag nor what that level's flags would take as a value names the subcommand.
// Cobra lets a flag it does not know take the next word, so an unknown flag before an
// unknown command is named instead: it may hide the real one.
func resolve(args []string) ([]string, int, error) {
	rest := make([]int, len(args))
	for i := range rest {
		rest[i] = i
	}
	var path []string
	at := len(args)
	for {
		parent := strings.Join(path, " ")
		k, hider := firstWord(args, rest, flagsFor(path))
		if k < 0 {
			return path, at, nil
		}
		word := args[rest[k]]
		name, ok := subcommandOf(parent, word)
		switch {
		case !ok && len(path) == 0 && hider != "":
			return nil, len(args), unknownFlag(hider, nil)
		case !ok && len(path) == 0:
			return nil, len(args), &UnknownCommandError{Word: word}
		case !ok:
			return path, at, nil
		case len(path) == 0:
			at = rest[k]
		}
		path = append(path, name)
		rest = append(rest[:k:k], rest[k+1:]...)
	}
}

// firstWord is cobra's stripFlags: the index in rest of the first word that is not a flag
// or a flag's value, -1 for none, and the first unknown flag skipped with the word after it.
func firstWord(args []string, rest []int, set flagSpec) (int, string) {
	hider := ""
	for k := 0; k < len(rest); k++ {
		tok := args[rest[k]]
		switch {
		case tok == "--":
			return -1, hider
		case !strings.HasPrefix(tok, "-"):
			return k, hider
		case strings.Contains(tok, "="):
		case strings.HasPrefix(tok, "--") || len(tok) == 2:
			if takes, known := set.takes(tok); takes {
				if !known && hider == "" {
					hider = tok
				}
				k++
			}
		}
	}
	return -1, hider
}

// UnknownCommandError is a first word that is not a kubectl v1.31 command.
type UnknownCommandError struct{ Word string }

func (e *UnknownCommandError) Error() string {
	msg := fmt.Sprintf("unknown command %q", e.Word)
	if s := Closest(e.Word, Commands()); s != "" {
		msg += fmt.Sprintf("; did you mean %q?", s)
	}
	return msg
}

// Commands lists kubectl's commands.
func Commands() []string { return strings.Fields(subcommands[""]) }

// Closest returns the candidate within edit distance 2 of word, the nearest first, or "".
func Closest(word string, candidates []string) string {
	best, bestD := "", 3
	for _, c := range candidates {
		if d := distance(word, c); d < bestD {
			best, bestD = c, d
		}
	}
	return best
}

// distance is the edit distance of a and b, counting a swap of two neighbours as one edit.
func distance(a, b string) int {
	d := make([][]int, len(a)+1)
	for i := range d {
		d[i] = make([]int, len(b)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(a)][len(b)]
}

// subcommandOf returns the subcommand word names under parent, resolving an alias.
func subcommandOf(parent, word string) (string, bool) {
	for _, s := range strings.Fields(subcommands[parent]) {
		if s == word {
			return s, true
		}
	}
	name, ok := aliases[parent+" "+word]
	return name, ok
}

// flagSpec maps each long name (without "--") to whether it takes a value, and each short
// letter to its long name.
type flagSpec struct {
	long  map[string]bool
	short map[byte]string
}

// takes reports, for a flag word without "=", whether cobra gives it the next word, and
// whether the flag is known at all: cobra gives an unknown one the next word too.
func (s flagSpec) takes(tok string) (takes, known bool) {
	name := strings.TrimPrefix(tok, "--")
	if !strings.HasPrefix(tok, "--") {
		name, known = s.short[tok[1]]
		if !known {
			return true, false
		}
	}
	takes, known = s.long[name]
	return takes || !known, known
}

// specs holds the flags of each command path in commandFlags, the global ones included.
var specs = func() map[string]flagSpec {
	m := map[string]flagSpec{"": newSpec(globalFlags)}
	for path, set := range commandFlags {
		m[path] = newSpec(globalFlags, set)
	}
	return m
}()

func newSpec(sets ...flagSet) flagSpec {
	s := flagSpec{long: map[string]bool{}, short: map[byte]string{}}
	for _, set := range sets {
		s.add(set.value, true)
		s.add(set.boolean, false)
	}
	return s
}

func (s flagSpec) add(words string, value bool) {
	for _, w := range strings.Fields(words) {
		long, short, _ := strings.Cut(w, "/")
		s.long[long] = value
		if short != "" {
			s.short[short[0]] = long
		}
	}
}

// flagsFor is the flags of path; a path with no table (a refused verb) has the global ones.
func flagsFor(path []string) flagSpec {
	if s, ok := specs[strings.Join(path, " ")]; ok {
		return s
	}
	return specs[""]
}
