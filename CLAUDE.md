# mcp-swap

## Project Description:

mcp-swap is a simple golang web server that makes stdio MCP servers available
under the `/m/:id` path. It is configured by a single YAML configuration file.

Running it is simple: `./mcp-swap -config config.yaml`

The server listens on the tailnet as a tsnset.Server. When a request comes in
the server will extract the Whois information to create an individualized
experience for the user.

The endpoints presented to the user are:

```
GET / - a plain HTML list of the MCP servers (plugs) available to the user
POST /m/{plugId} - proxies the request to a `plug.Plug`, starting if necessary
DELETE /m/{plugId} - stops the plug
```

All requests without a valid whois will return an HTTP 403 Forbidden for Authorization failure

## Technical and Development Details

The code repo currently has some stub elements to be developed.

- golang
- the YAML is parsed into a struct under the `config` package
- mcp-swap will dynamically start and stop mcp servers as child processes `exec.Command`
- cmd/mcp-swap/mcp-swap.go is the main() entry point for the project
- cmd/mcp-plug/mcp-plug.go is an example of a tsnet.Server{}. Use this as an example
- config.example.yaml is the canonical reference for available configuration parameters

## config.yaml

mcp-swap uses a single configuration file to get started.
This is the minimum configuration to get started:

```yaml
# plugs - dictionary of mcp server configurations that plug into mcp-swpa
plugs:
  # dictionary keys are strings used to identity the server internally
  ddg:
    # cmd: the command to run to start the MCP server
    # - required
    # - it is just a string, similar to what you would run on the CLI
    # - using `|` allows for comments in the command, these will be parsed out
    cmd: uvx duckduckgo-mcp-server

    # name: a descriptive name for the server
    # - optional
    name: "DuckDuckGo search"

    # description: a longer description more details for users
    # - optional
    description: Some longer description of the service.
```

See config.example.yaml for full configuration reference

## Testing

- `make test` - Use this when making iterative changes. Runs `go test` and `staticcheck`. Fix any static checking errors.

## Workflow Tasks

### Plan Improvements

Work plans are located in ai-plans/. Plans written by the user may be incomplete, contain inconsistencies or errors.

When the user asks to improve a plan follow these guidelines for expanding and improving it.

- Identify any inconsistencies.
- Expand plans out to be detailed specification of requirements and changes to be made.
- Plans should have at least these sections:
  - Title - very short, describes changes
  - Overview: A more detailed summary of goal and outcomes desired
  - Design Requirements: Detailed descriptions of what needs to be done
  - Testing Plan: Tests to be implemented
  - Checklist: A detailed list of changes to be made

Look for "plan expansion" as explicit instructions to improve a plan.

### Implementation of plans

When the user says "paint it", respond with "commencing automated assembly". Then implement the changes as described by the plan. Update the checklist as you complete items.

## General Rules

- when summarizing changes only include details that require further action (action items)
- when there are no action items, just say "Done."
