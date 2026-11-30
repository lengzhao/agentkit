// Package startup is AgentKit's process composition root, not its Runner owner.
package startup

import (
	"io"
	"os"

	"github.com/lengzhao/agentkit/runtime/application/launcher"
	"github.com/lengzhao/agentkit/runtime/application/terminal"
	"github.com/lengzhao/pluginkit/app"
	"github.com/lengzhao/pluginkit/app/plugins/file"
)

// Profile passes legacy arguments to the launcher. The application main owns
// its local signal subscription; default framework signal escalation is disabled.
func Profile() app.HostProfile {
	return app.HostProfile{
		Bootstrap: map[string]any{
			"bootstrap": map[string]any{"use": launcher.Kind, "config": map[string]any{"programName": os.Args[0], "processLogging": true}, "deps": map[string]any{"source": "files"}},
			"files":     map[string]any{"use": file.Kind},
		},
		Finish: func(err error, stderr io.Writer) int {
			return terminal.Report(terminal.UnwrapOperation(err, "bootstrap", launcher.Kind), stderr)
		},
	}
}
