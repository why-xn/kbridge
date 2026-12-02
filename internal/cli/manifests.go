package cli

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/why-xn/kbridge/internal/kubeargs"
)

const maxManifestBytes = 10 << 20

// manifestSource is one -f value: a local path, "-" for stdin, or a URL.
type manifestSource struct {
	value string
}

func (m manifestSource) isURL() bool {
	return strings.HasPrefix(m.value, "http://") || strings.HasPrefix(m.value, "https://")
}

// filenameFlags returns the -f/--filename values of a line kubectl reads, and
// args with those flags taken out and one "-f -" where the first one was.
// Only a flag kubectl reads as --filename counts: none after a real "--" (a
// container's command), and not logs -f, which is --follow.
func filenameFlags(args []string, line kubeargs.Line) (rest []string, sources []manifestSource) {
	drop := map[int]string{} // word index -> what is left of it
	at := -1
	for _, f := range line.Flags {
		if f.Name != "--filename" {
			continue
		}
		sources = append(sources, manifestSource{f.Value})
		drop[f.At] = strings.TrimSuffix(args[f.At][:f.Off], "-") // -Rf keeps -R; -f, -fX, --filename go
		if f.Next {
			drop[f.At+1] = ""
		}
		if at < 0 {
			at = f.At
		}
	}
	for i, a := range args {
		left, dropped := drop[i]
		if !dropped {
			rest = append(rest, a)
			continue
		}
		if left != "" {
			rest = append(rest, left)
		}
		if i == at {
			rest = append(rest, "-f", "-")
		}
	}
	return rest, sources
}

// localManifests makes local -f inputs work against a remote connector: kubectl
// runs on the connector, which cannot see the user's files or terminal. Every local
// file, directory and "-" is read here and sent as stdin behind a single
// "-f -"; http(s) URLs are fetched here too, since the connector fetches nothing.
// It returns ok=false when there is nothing to send.
func localManifests(args []string, stdin io.Reader) (newArgs []string, body []byte, ok bool, err error) {
	line, err := kubeargs.Parse(args)
	if err != nil {
		return nil, nil, false, lineRefusal(err)
	}
	if err := rejectKustomize(line); err != nil {
		return nil, nil, false, err
	}
	rest, sources := filenameFlags(args, line)
	recursive := flagSet(line, "--recursive")
	var buf bytes.Buffer
	for _, src := range sources {
		if err := appendManifest(&buf, src, recursive, stdin); err != nil {
			return nil, nil, false, err
		}
		ok = true
	}
	if !ok {
		return args, nil, false, nil
	}
	return rest, buf.Bytes(), true, nil
}

// appendManifest adds one source's documents to buf, each behind a "---"
// separator so multiple files (YAML or JSON) form one valid YAML stream.
func appendManifest(buf *bytes.Buffer, src manifestSource, recursive bool, stdin io.Reader) error {
	value := src.value
	if src.isURL() {
		data, err := fetchManifest(value)
		if err != nil {
			return err
		}
		writeDoc(buf, data)
		return nil
	}
	if value == "" {
		return fmt.Errorf("-f needs a file, a directory, a URL or -")
	}
	if value == "-" {
		data, err := io.ReadAll(stdin)
		if err != nil {
			return fmt.Errorf("reading manifests from stdin: %w", err)
		}
		writeDoc(buf, data)
		return nil
	}
	files, err := manifestFiles(value, recursive)
	if err != nil {
		return err
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("reading manifest %s: %w", f, err)
		}
		writeDoc(buf, data)
	}
	return nil
}

func writeDoc(buf *bytes.Buffer, data []byte) {
	buf.WriteString("---\n")
	buf.Write(data)
	buf.WriteString("\n")
}

// manifestFiles expands a path the way kubectl does: a file is itself; a
// directory yields its .yaml/.yml/.json files (subdirectories only with -R).
func manifestFiles(path string, recursive bool) ([]string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("reading manifest: %w", err)
	}
	if !info.IsDir() {
		return []string{path}, nil
	}
	var files []string
	err = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != path && !recursive {
				return fs.SkipDir
			}
			return nil
		}
		if isManifestFile(p) {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading manifest directory %s: %w", path, err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no .yaml, .yml or .json files in %s", path)
	}
	sort.Strings(files)
	return files, nil
}

func isManifestFile(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".yaml", ".yml", ".json":
		return true
	}
	return false
}

// fetchManifest downloads one manifest URL, capped at maxManifestBytes.
func fetchManifest(url string) ([]byte, error) {
	client := http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("fetching %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("fetching %s: status %d", url, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil {
		return nil, fmt.Errorf("fetching %s: %w", url, err)
	}
	if len(data) > maxManifestBytes {
		return nil, fmt.Errorf("fetching %s: larger than 10 MiB", url)
	}
	return data, nil
}

// rejectKustomize fails fast for any -k: kustomize would run on the connector,
// which can neither see local directories nor fetch remote bases.
func rejectKustomize(line kubeargs.Line) error {
	for _, f := range line.Flags {
		if f.Name == "--kustomize" {
			return fmt.Errorf("-k is not supported: run 'kubectl kustomize %s | kb %s -f -'", f.Value, line.Verb())
		}
	}
	return nil
}

// flagSet reports whether line gives the boolean flag name as anything but false.
func flagSet(line kubeargs.Line, name string) bool {
	for _, f := range line.Flags {
		if b, err := strconv.ParseBool(f.Value); f.Name == name && (!f.HasValue || err != nil || b) {
			return true
		}
	}
	return false
}
