package report

import (
	"bytes"
	"strings"
	"testing"

	"github.com/KazdelPotatoLover/culpa/internal/diagnose"
	"github.com/KazdelPotatoLover/culpa/internal/signature"
)

func TestHumanUsesCustomBaselineLabel(t *testing.T) {
	rep := diagnose.Report{
		Verdict:      diagnose.CausedByChange,
		BaselineRef:  "HEAD^",
		BaselineSHA:  "1234567890abcdef",
		ChangedFiles: []string{"value.txt"},
		Signature:    &signature.Signature{Kind: signature.KindTestNames, Value: []string{"TestValue"}},
		NewFailures:  []string{"TestValue"},
	}

	var out bytes.Buffer
	Human(&out, rep)
	text := out.String()
	for _, want := range []string{"HEAD^ (1234567)", "1 file(s) changed relative to HEAD^: value.txt"} {
		if !strings.Contains(text, want) {
			t.Errorf("output missing %q:\n%s", want, text)
		}
	}
}
