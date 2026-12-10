package rule

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/cplieger/go/errcode"
)

func TestCodeSpecsAreTheRuleRefusals(t *testing.T) {
	want := []errcode.Code{"task_already_open", "task_closed", "task_cycle", "task_draft", "task_not_owner", "task_taken", "task_transition"}
	specs := CodeSpecs()
	if got := slices.Sorted(maps.Keys(specs)); !slices.Equal(got, want) {
		t.Fatalf("CodeSpecs = %v, want %v", got, want)
	}
	for code, spec := range specs {
		if !code.Valid() || spec.Status != http.StatusConflict || !spec.NoEffect || spec.Remediation == "" {
			t.Errorf("%s: %+v, want a valid code answered 409 with no effect and a remediation", code, spec)
		}
	}
}
