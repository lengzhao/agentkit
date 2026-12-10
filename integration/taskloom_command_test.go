//go:build integration

package integration_test

import (
	"context"
	"testing"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/testing/presettest"
	"github.com/lengzhao/pluginkit/build"
)

// The /task command comes from platform/taskloom itself, so it must be found
// when that platform sits under multiplex next to a human-facing platform, as
// the overlay in presets/taskloom.yaml describes
// (integration/testdata/taskloom-commands.yaml is that overlay).
func TestIntegrationTaskloomTaskCommandUnderMultiplex(t *testing.T) {
	t.Setenv("TASKLOOM_AUTHORIZATION", "Bearer test-taskloom")
	t.Setenv("DEEPSEEK_API_KEY", "test-deepseek-key")
	doc := presettest.Load(t, "presets/taskloom.yaml", "integration/testdata/taskloom-commands.yaml")
	graph := doc.ToGraph()
	_, result, err := build.Build[agentkit.Runner](context.Background(), graph, doc.RootID)
	if err != nil {
		t.Fatal(err)
	}
	for _, inst := range build.CollectInstances[agentkit.CommandProvider](result) {
		for _, cmd := range inst.Value.Commands() {
			if cmd.Name() == "task" {
				if inst.ID != "platform.taskloom" {
					t.Fatalf("/task contributed by %s", inst.ID)
				}
				return
			}
		}
	}
	t.Fatal("/task command not collected from platform.taskloom")
}
