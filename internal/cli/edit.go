package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// EditHandler handles the kubectl edit command locally.
// It fetches the resource YAML, opens it in an editor, and applies changes.
type EditHandler struct {
	client         *ControlPlaneClient
	clusterName    string
	timeout        time.Duration
	originalArgs   []string
	resourceType   string
	resourceName   string
	namespace      string
	outputFormat   string
	additionalArgs []string
}

// NewEditHandler creates a new edit handler from kubectl edit arguments.
func NewEditHandler(args []string) (*EditHandler, error) {
	if !stdinIsTerminal() {
		return nil, &failure{kindUsage, "kb edit opens an editor and needs a terminal: change the manifest and run 'kb apply -f -' instead"}
	}
	controlPlaneURL, err := requireURL()
	if err != nil {
		return nil, err
	}

	clusterName := currentCluster()
	if clusterName == "" {
		return nil, errNoCluster()
	}

	h := &EditHandler{
		client:       newAuthenticatedClientWithTimeout(controlPlaneURL, commandTimeout()+10*time.Second),
		clusterName:  clusterName,
		timeout:      commandTimeout(),
		originalArgs: args,
	}

	if err := h.parseArgs(args); err != nil {
		return nil, err
	}

	return h, nil
}

// parseArgs parses the edit command arguments to extract resource info.
func (h *EditHandler) parseArgs(args []string) error {
	// Skip "edit" verb
	if len(args) == 0 {
		return fmt.Errorf("edit requires a resource type and name")
	}

	remaining := args
	if remaining[0] == "edit" {
		remaining = remaining[1:]
	}

	// Parse flags and positional arguments
	for i := 0; i < len(remaining); i++ {
		arg := remaining[i]

		switch {
		case arg == "-n" || arg == "--namespace":
			if i+1 >= len(remaining) {
				return fmt.Errorf("flag %s requires a value", arg)
			}
			h.namespace = remaining[i+1]
			i++
		case strings.HasPrefix(arg, "-n="):
			h.namespace = strings.TrimPrefix(arg, "-n=")
		case strings.HasPrefix(arg, "--namespace="):
			h.namespace = strings.TrimPrefix(arg, "--namespace=")
		case arg == "-o" || arg == "--output":
			if i+1 >= len(remaining) {
				return fmt.Errorf("flag %s requires a value", arg)
			}
			h.outputFormat = remaining[i+1]
			i++
		case strings.HasPrefix(arg, "-o="):
			h.outputFormat = strings.TrimPrefix(arg, "-o=")
		case strings.HasPrefix(arg, "--output="):
			h.outputFormat = strings.TrimPrefix(arg, "--output=")
		case strings.HasPrefix(arg, "-"):
			// Collect other flags for later use
			h.additionalArgs = append(h.additionalArgs, arg)
			// Check if it's a flag with a value
			if i+1 < len(remaining) && !strings.HasPrefix(remaining[i+1], "-") {
				h.additionalArgs = append(h.additionalArgs, remaining[i+1])
				i++
			}
		default:
			// Positional argument: could be "type/name" or "type name"
			if strings.Contains(arg, "/") {
				parts := strings.SplitN(arg, "/", 2)
				h.resourceType = parts[0]
				h.resourceName = parts[1]
			} else if h.resourceType == "" {
				h.resourceType = arg
			} else if h.resourceName == "" {
				h.resourceName = arg
			}
		}
	}

	if h.resourceType == "" {
		return fmt.Errorf("edit requires a resource type")
	}
	if h.resourceName == "" {
		return fmt.Errorf("edit requires a resource name")
	}

	return nil
}

// SetReason attaches a justification to the fetch and apply this edit performs,
// for guardrails that require one.
func (h *EditHandler) SetReason(reason string) {
	h.client.SetReason(reason)
}

// Execute performs the edit workflow: fetch, edit locally, apply.
func (h *EditHandler) Execute() error {
	// Step 1: Fetch the current resource YAML
	yaml, err := h.fetchResource()
	if err != nil {
		return fmt.Errorf("failed to fetch resource: %w", err)
	}

	// Step 2: Write to temp file
	tmpFile, err := h.createTempFile(yaml)
	if err != nil {
		return fmt.Errorf("failed to create temp file: %w", err)
	}
	defer os.Remove(tmpFile)

	// Step 3: Get original content hash for comparison
	originalContent := yaml

	// Step 4: Open editor
	if err := h.openEditor(tmpFile); err != nil {
		return fmt.Errorf("failed to open editor: %w", err)
	}

	// Step 5: Read modified content
	modifiedContent, err := os.ReadFile(tmpFile)
	if err != nil {
		return fmt.Errorf("failed to read modified file: %w", err)
	}

	// Step 6: Check if content changed
	if string(modifiedContent) == originalContent {
		fmt.Println("Edit cancelled, no changes made.")
		return nil
	}

	// Step 7: Apply the changes
	if err := h.applyChanges(modifiedContent); err != nil {
		return fmt.Errorf("failed to apply changes: %w", err)
	}

	return nil
}

// fetchResource retrieves the resource YAML from the cluster.
func (h *EditHandler) fetchResource() (string, error) {
	// Build get command: get <type>/<name> -o yaml
	args := []string{"get", fmt.Sprintf("%s/%s", h.resourceType, h.resourceName), "-o", "yaml"}
	args = append(args, h.additionalArgs...)

	resp, err := h.client.ExecCommand(h.clusterName, args, h.namespace, int(h.timeout.Seconds()))
	if err != nil {
		return "", err
	}

	if resp.ExitCode != 0 {
		if resp.Error != "" {
			return "", fmt.Errorf("%s", resp.Error)
		}
		if msg := strings.TrimSpace(resp.Stderr + resp.Output); msg != "" {
			return "", fmt.Errorf("%s", msg)
		}
		return "", fmt.Errorf("command failed with exit code %d", resp.ExitCode)
	}
	fmt.Fprint(os.Stderr, resp.Stderr) // warnings are shown, never put in the editor's buffer
	return resp.Output, nil
}

// createTempFile creates a temporary file with the resource YAML.
func (h *EditHandler) createTempFile(content string) (string, error) {
	// Create temp file with descriptive name
	filename := fmt.Sprintf("kbridge-edit-%s-%s-*.yaml", h.resourceType, h.resourceName)
	tmpFile, err := os.CreateTemp("", filename)
	if err != nil {
		return "", err
	}
	defer tmpFile.Close()

	if _, err := tmpFile.WriteString(content); err != nil {
		os.Remove(tmpFile.Name())
		return "", err
	}

	return tmpFile.Name(), nil
}

// openEditor opens the specified file in the user's preferred editor.
func (h *EditHandler) openEditor(filepath string) error {
	cmd := editorCommand(getEditor(), filepath)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	return cmd.Run()
}

// editorCommand builds the editor invocation for file. As kubectl does, a
// value with a quote, double quote or backslash is run by sh so its quoting
// works (`sed -i s/a\ b/c/`), with file passed as "$@" rather than spliced
// into the script; any other value is split on whitespace ("code --wait").
// Windows always splits: its paths are full of backslashes and it has no sh.
func editorCommand(editor, file string) *exec.Cmd {
	if strings.ContainsAny(editor, `'"\`) && runtime.GOOS != "windows" {
		return exec.Command("sh", "-c", editor+` "$@"`, "sh", file)
	}
	words := strings.Fields(editor)
	if len(words) == 0 {
		words = []string{"vi"}
	}
	return exec.Command(words[0], append(words[1:], file)...)
}

// getEditor returns the user's preferred editor.
func getEditor() string {
	// Check KUBE_EDITOR first (kubectl convention)
	if editor := os.Getenv("KUBE_EDITOR"); editor != "" {
		return editor
	}

	// Then EDITOR
	if editor := os.Getenv("EDITOR"); editor != "" {
		return editor
	}

	// Then VISUAL
	if editor := os.Getenv("VISUAL"); editor != "" {
		return editor
	}

	// Default to vi
	return "vi"
}

// applyChanges writes the modified YAML back to the cluster.
func (h *EditHandler) applyChanges(content []byte) error {
	// Create temp file for apply
	tmpFile, err := os.CreateTemp("", "kbridge-apply-*.yaml")
	if err != nil {
		return fmt.Errorf("failed to create temp file: %w", err)
	}
	defer os.Remove(tmpFile.Name())

	if _, err := tmpFile.Write(content); err != nil {
		tmpFile.Close()
		return fmt.Errorf("failed to write temp file: %w", err)
	}
	tmpFile.Close()

	// Read the file content for sending to control plane
	fileContent, err := os.ReadFile(tmpFile.Name())
	if err != nil {
		return fmt.Errorf("failed to read temp file: %w", err)
	}

	// replace, like kubectl edit, writes the object as edited: unlike apply it adds no
	// last-applied annotation, and the fetched resourceVersion makes a concurrent change a conflict
	args := []string{"replace", "-f", "-"}

	resp, err := h.client.ExecCommandWithStdin(h.clusterName, args, h.namespace, int(h.timeout.Seconds()), string(fileContent))
	if err != nil {
		return err
	}

	resp.print()

	if resp.ExitCode != 0 {
		if resp.Error != "" {
			return fmt.Errorf("%s", resp.Error)
		}
		return fmt.Errorf("replace failed with exit code %d", resp.ExitCode)
	}

	return nil
}

// isEditCommand checks if the given args represent an edit command.
func isEditCommand(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "edit" {
			return true
		}
		// Skip flag values
		if arg == "-n" || arg == "--namespace" || arg == "-o" || arg == "--output" {
			i++ // skip the next arg which is the flag value
			continue
		}
		// Skip flags with values attached
		if strings.HasPrefix(arg, "-") {
			continue
		}
		// We hit a non-flag argument that isn't "edit", so edit is not the verb
		return false
	}
	return false
}

// resourceIdentifier returns a string identifying the resource being edited.
func (h *EditHandler) resourceIdentifier() string {
	id := fmt.Sprintf("%s/%s", h.resourceType, h.resourceName)
	if h.namespace != "" {
		id = fmt.Sprintf("%s (namespace: %s)", id, h.namespace)
	}
	return id
}

// TempFilePath returns a safe temp file path for the resource.
func (h *EditHandler) TempFilePath() string {
	safeName := strings.ReplaceAll(h.resourceName, "/", "-")
	safeType := strings.ReplaceAll(h.resourceType, "/", "-")
	return filepath.Join(os.TempDir(), fmt.Sprintf("kbridge-edit-%s-%s.yaml", safeType, safeName))
}
