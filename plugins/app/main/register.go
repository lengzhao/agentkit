// Package mainplugin registers AgentKit's application main kind.
package mainplugin

import (
	"github.com/lengzhao/agentkit/runtime/application"
	"github.com/lengzhao/pluginkit"
)

func init() { pluginkit.Register(application.Kind, application.New) }
