package rule

import (
	"strings"
	"testing"
)

// TestCaptureHelp is the rule half of design section 10 "The capture rule
// is discoverable": the help text states section 3.10's rule in its words.
func TestCaptureHelp(t *testing.T) {
	const words = "When the human owner floats an uncommitted idea, record a draft, " +
		"quote the relevant words in its body, identify the chat and date, " +
		"and tell the owner the draft ID."
	for _, want := range []string{
		words,
		`"we should probably"`,
		`"later"`,
		`"in a few weeks"`,
		`"noted as draft T88"`,
		"survives compaction",
		"promote it, drop it or leave it",
		"grelot work draft",
	} {
		if !strings.Contains(CaptureHelp, want) {
			t.Errorf("CaptureHelp lacks %q", want)
		}
	}
	if n := strings.Count(CaptureHelp, words); n != 1 {
		t.Errorf("CaptureHelp states the rule %d times, want once", n)
	}
	if !strings.HasSuffix(CaptureHelp, "\n") || strings.HasSuffix(CaptureHelp, "\n\n") {
		t.Errorf("CaptureHelp does not end in exactly one newline")
	}
	for i, line := range strings.Split(strings.TrimSuffix(CaptureHelp, "\n"), "\n") {
		if line != strings.TrimSpace(line) && !strings.HasPrefix(line, "  ") {
			t.Errorf("line %d has stray whitespace: %q", i+1, line)
		}
	}
}
