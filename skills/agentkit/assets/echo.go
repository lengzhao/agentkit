package example

import (
	"context"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/pluginkit"
)

type EchoInput struct {
	Text string `json:"text" jsonschema:"Text to repeat"`
}

func NewEcho(_ struct{}, _ struct{}) (agentkit.Tool, error) {
	return agentkit.NewTool[EchoInput, EchoInput]("demo_echo",
		func(_ context.Context, in EchoInput) (EchoInput, error) { return in, nil }).
		Description("Repeat the supplied text.").Build()
}

func init() { pluginkit.Register("tool/demo-echo", NewEcho) }
