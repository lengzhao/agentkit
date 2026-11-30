package main

import (
	_ "github.com/lengzhao/agentkit/plugins"
	"github.com/lengzhao/agentkit/startup"
	"github.com/lengzhao/pluginkit/app"
)

func main() { app.Main(startup.Profile()) }
