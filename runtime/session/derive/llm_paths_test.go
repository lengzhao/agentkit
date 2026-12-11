package derive_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/runtime/session/derive"
	rtworkspace "github.com/lengzhao/agentkit/runtime/workspace"
)

// Free text that merely contains "local:" / "global:" must reach the model
// unchanged; only structured path fields are converted (NEX-4776).
func TestPrepareMessagesForLLMKeepsScopedTokensInFreeText(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	ws := rtworkspace.Static(root)
	texts := []string{
		"curl http://nex-api.nex.svc.cluster.local:8080/healthz",
		"connect db.local:5432 and x.global:443",
		"see `local:foo` and global:skills/x",
		"read local:notes/a.md",
	}
	for _, text := range texts {
		msgs := []agentkit.ModelMessage{
			{Role: "user", Content: []agentkit.ContentPart{{Type: "text", Text: text}}},
			{Role: "tool", ToolResults: []agentkit.ToolResult{{ID: "c1", Name: "bash", Content: text}}},
		}
		out, err := derive.PrepareMessagesForLLM(context.Background(), msgs, ws, 0, []string{agentkit.ModalityText})
		if err != nil {
			t.Fatal(err)
		}
		if got := out[0].Content[0].Text; got != text {
			t.Errorf("user text rewritten: got %q want %q", got, text)
		}
		if got := out[1].ToolResults[0].Content; got != text {
			t.Errorf("tool result rewritten: got %q want %q", got, text)
		}
	}
}

func TestPrepareMessagesForLLMResolvesSpillPath(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	ws := rtworkspace.Static(root)
	msgs := []agentkit.ModelMessage{{
		Role: "tool",
		ToolResults: []agentkit.ToolResult{{
			ID: "c1", Name: "bash", Content: "ok",
			Audit: map[string]string{derive.AuditSpillPath: "local:work/spill/out.txt"},
		}},
	}}
	out, err := derive.PrepareMessagesForLLM(context.Background(), msgs, ws, 0, []string{agentkit.ModalityText})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "work", "spill", "out.txt")
	if got := out[0].ToolResults[0].Audit[derive.AuditSpillPath]; got != want {
		t.Fatalf("spill path = %q want %q", got, want)
	}
}
