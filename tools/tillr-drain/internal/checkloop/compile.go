package checkloop

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/workflow"
)

// CompileRoot validates every declared workflow and check-loop spec before the
// drain starts dispatching work or accepts a pass-boundary policy reload.
func CompileRoot(root string) error {
	for _, dir := range []string{"config/tillr/workflows"} {
		base := filepath.Join(root, dir)
		entries, err := os.ReadDir(base)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("workflow directory %s: %w", base, err)
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(entry.Name()))
			if ext != ".json" && ext != ".toml" {
				continue
			}
			path := filepath.Join(base, entry.Name())
			if _, err := workflow.CompileFile(path, workflow.CompileOptions{
				WorkflowLayers: []workflow.Layer{{Name: "repository", Root: base}},
				AssetLayers:    []workflow.Layer{{Name: "repository", Root: root}},
			}); err != nil {
				return fmt.Errorf("compile declared workflow %s: %w", path, err)
			}
		}
	}
	return nil
}
