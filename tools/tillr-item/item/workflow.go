package item

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/mschulkind-oss/tillr/setupcheck"
)

var workflowRefShape = regexp.MustCompile(`^[a-z][a-z0-9-]*@v[1-9][0-9]*$`)

// WorkflowRefValid reports whether a reference names a versioned workflow file.
func WorkflowRefValid(ref string) bool { return workflowRefShape.MatchString(ref) }

// ResolveWorkflowsDir resolves the installed workflows directory ($TILLR_INSTALL_ROOT/workflows),
// or the source checkout's config/tillr/workflows when invoked directly from tillr's source
// checkout. It never falls back to an operated repository's config/tillr/workflows.
func ResolveWorkflowsDir() (string, error) {
	root, err := setupcheck.ResolveInstallRoot()
	if err != nil {
		return "", fmt.Errorf("cannot locate tillr installation for workflows: %w", err)
	}
	dir := filepath.Join(root, "workflows")
	info, err := os.Stat(dir)
	if err == nil {
		if !info.IsDir() {
			return "", fmt.Errorf("installed workflows directory %s is not a directory", dir)
		}
		return dir, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		if wfDir, ok := setupcheck.CheckoutWorkflowsDir(root); ok {
			return wfDir, nil
		}
	}
	return "", fmt.Errorf("installed workflows directory %s: %w", dir, err)
}

// ResolveWorkflowFile resolves ref (<name>@v<N>) against charter workflows first,
// then root/config/tillr/workflows, falling back to the tillr installation when no
// file exists in the operated repository. It returns the resolved path and whether
// it came from the repository or its charter.
func ResolveWorkflowFile(root, ref string) (string, bool, error) {
	return setupcheck.ResolveWorkflowFile(root, ref)
}
