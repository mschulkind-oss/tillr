package boundary

import (
	"strings"
	"testing"
)

func TestDeliveryPromptForOmitsMissingForkCatalog(t *testing.T) {
	t.Parallel()
	if strings.Contains(DeliveryPrompt, "bin/pi-forks.list") {
		t.Fatalf("DeliveryPrompt names bin/pi-forks.list:\n%s", DeliveryPrompt)
	}
	noForks := DeliveryPromptFor(nil)
	if strings.Contains(noForks, "bin/pi-forks.list") {
		t.Fatalf("DeliveryPromptFor(nil) names bin/pi-forks.list:\n%s", noForks)
	}
	if !strings.Contains(noForks, `"kind": "repo"`) {
		t.Fatalf("DeliveryPromptFor(nil) missing repo shape:\n%s", noForks)
	}
	withForks := DeliveryPromptFor(map[string]bool{"pi": true, "zeta": true})
	if strings.Contains(withForks, "bin/pi-forks.list") {
		t.Fatalf("DeliveryPromptFor(forks) names bin/pi-forks.list:\n%s", withForks)
	}
	if !strings.Contains(withForks, "Valid forks: pi, zeta.") {
		t.Fatalf("DeliveryPromptFor(forks) missing fork list:\n%s", withForks)
	}
	for name, prompt := range map[string]string{
		"DeliveryPrompt":           DeliveryPrompt,
		"DeliveryPromptFor(nil)":   noForks,
		"DeliveryPromptFor(forks)": withForks,
	} {
		if !strings.Contains(prompt, "write_paths") || !strings.Contains(prompt, "do not run tests or diagnose") {
			t.Fatalf("%s missing write_paths / no-test-or-diagnose guidance:\n%s", name, prompt)
		}
		if !strings.Contains(prompt, "never grep or search .tillr/") {
			t.Fatalf("%s missing .tillr/ grep prohibition:\n%s", name, prompt)
		}
	}
}
