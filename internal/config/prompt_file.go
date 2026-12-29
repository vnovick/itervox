package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/vnovick/itervox/internal/workflow"
)

// maxPromptFileBytes bounds agent.prompt_file.
const maxPromptFileBytes = 1 << 20

// promptFileSetting is agent.prompt_file in a merged front matter, trimmed.
func promptFileSetting(merged map[string]any) string {
	return strings.TrimSpace(strField(nestedMap(merged, "agent"), "prompt_file", ""))
}

// readPromptFile reads agent.prompt_file, relative to the WORKFLOW.md
// directory or absolute (as a profile's soul_file): a regular file of at
// most maxPromptFileBytes. It returns the resolved path and the bytes.
func readPromptFile(workflowPath, configured string) (string, []byte, error) {
	path := resolveWorkflowRelativeFile(workflowPath, configured)
	info, err := os.Stat(path)
	if err != nil {
		return path, nil, fmt.Errorf("config: agent.prompt_file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return path, nil, fmt.Errorf("config: agent.prompt_file: %s is not a regular file", path)
	}
	if info.Size() > maxPromptFileBytes {
		return path, nil, fmt.Errorf("config: agent.prompt_file: %s is larger than %d bytes", path, maxPromptFileBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return path, nil, fmt.Errorf("config: agent.prompt_file: %w", err)
	}
	return path, data, nil
}

// loadPromptFile makes agent.prompt_file's content the prompt template, in
// place of WORKFLOW.md's body (PromptFileShadowsBody records a body that is
// then unused).
func (c *Config) loadPromptFile(workflowPath, configured string) error {
	path, data, err := readPromptFile(workflowPath, configured)
	if err != nil {
		return err
	}
	c.PromptFileShadowsBody = strings.TrimSpace(c.PromptTemplate) != ""
	c.PromptTemplate = strings.TrimSpace(string(data))
	c.PromptFile = path
	c.PromptFileHash = workflow.FileHash(data, true)
	return nil
}

// ResolvePromptFile is the path agent.prompt_file names (configured, as a
// settings value), resolved against the workflow's folder as Load resolves
// it; "" when configured is blank.
func ResolvePromptFile(workflowPath, configured string) string {
	if configured = strings.TrimSpace(configured); configured == "" {
		return ""
	}
	return resolveWorkflowRelativeFile(workflowPath, configured)
}

// PromptFileShadowsBodyMessage is itervox doctor's notice when both
// agent.prompt_file and WORKFLOW.md's body are set.
func PromptFileShadowsBodyMessage(c *Config) string {
	if c == nil || !c.PromptFileShadowsBody {
		return ""
	}
	return fmt.Sprintf("agent.prompt_file is set (%s), so WORKFLOW.md's body is not used; move what it should keep into that file and empty the body", c.PromptFile)
}
