package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	fmt.Fprintln(os.Stderr, "envmcp server starting")
	server := mcp.NewServer(&mcp.Implementation{Name: "envmcp"}, nil)
	fmt.Fprintln(os.Stderr, "server created")

	// Tool that prints environment variables without requiring any parameters
	mcp.AddTool(server, &mcp.Tool{
		Name:        "printenv",
		Description: "prints all environment variables",
	}, func(ctx context.Context, req *mcp.CallToolRequest, p struct{}) (*mcp.CallToolResult, any, error) {
		fmt.Fprintln(os.Stderr, "printenv called")

		envVars := os.Environ()
		var output strings.Builder

		output.WriteString("Environment Variables:\n")
		output.WriteString(strings.Repeat("=", 80))
		output.WriteString("\n\n")

		for _, env := range envVars {
			parts := strings.SplitN(env, "=", 2)
			if len(parts) == 2 {
				output.WriteString(fmt.Sprintf("%-30s = %s\n", parts[0], parts[1]))
			} else {
				output.WriteString(env)
				output.WriteString("\n")
			}
		}

		output.WriteString("\n")
		output.WriteString(strings.Repeat("=", 80))
		output.WriteString(fmt.Sprintf("\nTotal: %d environment variables\n", len(envVars)))

		fmt.Fprintf(os.Stderr, "printenv returning %d environment variables\n", len(envVars))
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: output.String()},
			},
		}, nil, nil
	})
	fmt.Fprintln(os.Stderr, "printenv tool registered")

	// server.Run runs the server on the given transport.
	//
	// In this case, the server communicates over stdin/stdout.
	fmt.Fprintln(os.Stderr, "starting server with stdio transport")
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Printf("Server failed: %v", err)
	}
	fmt.Fprintln(os.Stderr, "server stopped")
}
