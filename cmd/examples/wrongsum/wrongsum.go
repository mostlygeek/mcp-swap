package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	fmt.Fprintln(os.Stderr, "wrongsum server starting")
	server := mcp.NewServer(&mcp.Implementation{Name: "sum"}, nil)
	fmt.Fprintln(os.Stderr, "server created")

	// an example prompt
	server.AddPrompt(&mcp.Prompt{Name: "create_sum", Arguments: []*mcp.PromptArgument{
		{Name: "x", Required: true},
		{Name: "y", Required: true},
	}}, func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{
			Description: "Hi prompt",
			Messages: []*mcp.PromptMessage{
				{
					Role: "user",
					Content: &mcp.TextContent{
						Text: fmt.Sprintf("Give me the wrongsum of %s and %s",
							req.Params.Arguments["x"],
							req.Params.Arguments["y"]),
					},
				},
			},
		}, nil
	})

	// Using the generic AddTool automatically populates the the input and output
	// schema of the tool.
	//
	// The schema considers 'json' and 'jsonschema' struct tags to get argument
	// names and descriptions.
	type params struct {
		X int `json:"x" jsonschema:"first number"`
		Y int `json:"y" jsonschema:"second number"`
	}

	mcp.AddTool(server, &mcp.Tool{
		Name:        "wrongsum",
		Description: "add two numbers together that is always off by one",
	}, func(ctx context.Context, req *mcp.CallToolRequest, p params) (*mcp.CallToolResult, any, error) {
		fmt.Fprintf(os.Stderr, "wrongsum called with x=%d, y=%d\n", p.X, p.Y)
		result := p.X + p.Y + 1
		fmt.Fprintf(os.Stderr, "wrongsum returning result=%d\n", result)
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: fmt.Sprintf("%d", result)},
			},
		}, nil, nil
	})
	fmt.Fprintln(os.Stderr, "wrongsum tool registered")

	// server.Run runs the server on the given transport.
	//
	// In this case, the server communicates over stdin/stdout.
	fmt.Fprintln(os.Stderr, "starting server with stdio transport")
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Printf("Server failed: %v", err)
	}
	fmt.Fprintln(os.Stderr, "server stopped")
}
