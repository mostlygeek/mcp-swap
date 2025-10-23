package main

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	server := mcp.NewServer(&mcp.Implementation{Name: "timemcp"}, nil)

	server.AddResource(&mcp.Resource{
		Name:     "timezones",
		MIMEType: "text/plain",
		URI:      "embedded:timezones",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		u, err := url.Parse(req.Params.URI)
		if err != nil {
			return nil, err
		}
		if u.Scheme != "embedded" {
			return nil, fmt.Errorf("wrong scheme: %q", u.Scheme)
		}
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{URI: req.Params.URI, MIMEType: "text/plain", Text: `Available timezones:
- UTC
- America/New_York
- America/Los_Angeles
- Europe/London
- Europe/Paris
- Asia/Tokyo
- Australia/Sydney
- Africa/Cairo
- Pacific/Auckland`},
			},
		}, nil
	})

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
