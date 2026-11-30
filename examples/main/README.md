# Runnable application main

From the repository root:

```sh
go run ./cmd/agent --app-config examples/main/app.yaml
```

The bootstrap still supports the existing `config` commands and `-manager` mode.
This file selects a real `main` Runnable; it is not the Runner graph and does not
replace your existing `config.yaml`. The main plugin uses the original AgentKit
L0/L1 resolver and passes the same build result to the Runner.

Explicit `-base`, `-config`, and `-log-level` override this main kind's metadata;
otherwise main-file values win over the old environment/defaults. An explicit
`-config ''` disables overlays as before. Paths remain relative to the process cwd.
Custom Runnable kinds may be selected, but cannot be combined with explicit
AgentKit runtime overrides whose schema they do not declare. No file is discovered
implicitly, and `--help` does not load this file or start a Runner.
