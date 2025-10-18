# About

This is a first pass plan with claude to get the repo into a working state

- make `make test` work
- the current stub code is inconsistent with config.example.yaml and needs to be made consistent
- update internal/config to be consistent with config.example.yaml
  - update tests to verify configuration and default values are correct
  - use config.example.yaml as the canonical truth about what options should be supported
- ## plug.Manager - manages all available and running plug.Plug for a user
  - one manager for unique user ID available
  - plugs are started on first request
  - plugs will stop according to their TTL
  - when a `DELETE /m/:plug_id` is sent it will immediately stop the plug
- create a working version of `cmd/mcp-swap/mcp-swap.go`
  - starts a tsnet.Server (use cmd/examples/mcp-plug/mcp-plug.go as example)
  - Endpoints:
    - `GET /` - lists the MCP servers available to the current user
    - `POST /m/:plug_id` - proxies the request to a plug. requires a session id unless it is an initialiation json rpc request.
    - `GET /m/:plug_id` - 405 method not allowed (not supported)
    - `DELETE /m/:plug_id` - stops the plug, use the session id
  - watches a signal to shutdown cleanly
    - will shutdown all active plug.Manager instances in parallel calling plug.Close()
