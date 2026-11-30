// Package launcherplugin registers AgentKit's bootstrap launcher kind.
package launcherplugin

import (
	"github.com/lengzhao/agentkit/runtime/application/launcher"
	"github.com/lengzhao/pluginkit"
)

func init() { pluginkit.Register(launcher.Kind, launcher.New) }
