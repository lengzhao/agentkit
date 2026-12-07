//go:build integration

package integration_test

import (
	"reflect"
	"testing"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/config"
	_ "github.com/lengzhao/agentkit/plugins"
	"github.com/lengzhao/agentkit/testing/agenttest"
	"github.com/lengzhao/pluginkit/build"
	"github.com/lengzhao/pluginkit/manager"
	"gopkg.in/yaml.v3"
)

func TestIntegrationEventRoutingAssembly(t *testing.T) {
	t.Setenv("AGENTKIT_EVENT_TEST_AUTH", "Bearer integration-test")
	for _, kind := range []string{"platform/lark", "platform/feishu", "platform/slack", "platform/taskloom"} {
		t.Run(kind, func(t *testing.T) {
			cfg := map[string]any{}
			deps := map[string]any{"workspace": "workspace"}
			switch kind {
			case "platform/lark", "platform/feishu":
				cfg = map[string]any{"appId": "test", "appSecret": "test", "eventRoutes": map[string]any{"drive.file.created_v1": map[string]any{"agentId": "worker"}}}
			case "platform/slack":
				cfg = map[string]any{"botToken": "test", "appToken": "test", "eventRoutes": map[string]any{"channel_archive": map[string]any{"agentId": "worker"}}}
			case "platform/taskloom":
				cfg = map[string]any{"baseUrl": "http://127.0.0.1:1/v1", "authorizationEnv": "AGENTKIT_EVENT_TEST_AUTH", "agentId": "worker"}
				deps = nil
			}
			graph := map[string]any{"source": map[string]any{"use": kind, "config": cfg, "deps": deps}, "workspace": map[string]any{"use": "workspace/default", "config": map[string]any{"global": t.TempDir(), "local": t.TempDir()}}}
			if deps == nil {
				delete(graph["source"].(map[string]any), "deps")
				delete(graph, "workspace")
			}
			raw, err := yaml.Marshal(graph)
			if err != nil {
				t.Fatal(err)
			}
			resolved, err := config.ResolveYAML(t.TempDir(), raw)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := manager.FromYAML(resolved)
			if err != nil {
				t.Fatal(err)
			}
			want := reflect.TypeOf((*agentkit.Platform)(nil)).Elem()
			if err = build.ValidatePlan(doc.ToGraph(), doc.RootID, want); err != nil {
				t.Fatal(err)
			}
			platform := agenttest.Build[agentkit.Platform](t, doc.ToGraph(), doc.RootID)
			if platform == nil {
				t.Fatal("missing platform")
			}
		})
	}
}
