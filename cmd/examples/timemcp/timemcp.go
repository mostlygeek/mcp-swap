package main

import (
	"context"
	"log"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	server := mcp.NewServer(&mcp.Implementation{Name: "timemcp"}, nil)

	// Using the generic AddTool automatically populates the input and output
	// schema of the tool.
	//
	// The schema considers 'json' and 'jsonschema' struct tags to get argument
	// names and descriptions.
	type params struct {
		Format string `json:"format" jsonschema:"Go time format string (default: RFC3339)"`
	}

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_time",
		Description: "get the current time in the specified Go time format",
	}, func(ctx context.Context, req *mcp.CallToolRequest, p params) (*mcp.CallToolResult, any, error) {
		format := p.Format
		if format == "" {
			format = time.RFC3339
		}

		currentTime := time.Now().Format(format)

		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: currentTime},
			},
		}, nil, nil
	})

	// server.Run runs the server on the given transport.
	//
	// In this case, the server communicates over stdin/stdout.
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Printf("Server failed: %v", err)
	}
}
